package reader

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	bluez      = "org.bluez"
	adapterIF  = bluez + ".Adapter1"
	deviceIF   = bluez + ".Device1"
	serviceIF  = bluez + ".GattService1"
	charIF     = bluez + ".GattCharacteristic1"
	properties = "org.freedesktop.DBus.Properties"
	objects    = "org.freedesktop.DBus.ObjectManager"
)

type props = map[string]dbus.Variant
type inventory = map[dbus.ObjectPath]map[string]props

// Use a private bus per operation. Closing it also retires all match rules
// and the caller's BlueZ discovery/notification ownership on error paths.
func blueBus(ctx context.Context, scanning bool) (*dbus.Conn, chan *dbus.Signal, error) {
	c, err := dbus.SystemBusPrivate(dbus.WithSignalHandler(dbus.NewSequentialSignalHandler()))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrBluetooth, err)
	}
	// Auth and Hello have no context parameter. Closing this private bus
	// interrupts the handshake without affecting other devices.
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	if err = c.Auth(nil); err == nil {
		err = c.Hello()
	}
	if !stop() || err != nil {
		c.Close()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fmt.Errorf("%w: %w", ErrBluetooth, err)
	}
	ch := make(chan *dbus.Signal, 64)
	c.Signal(ch)
	interfaces := []string{properties}
	if scanning {
		interfaces = append(interfaces, objects)
	}
	for _, iface := range interfaces {
		if err = c.AddMatchSignalContext(ctx, dbus.WithMatchSender(bluez), dbus.WithMatchInterface(iface)); err != nil {
			c.Close()
			return nil, nil, err
		}
	}
	return c, ch, nil
}

func snapshot(ctx context.Context, c *dbus.Conn) (inventory, error) {
	var all inventory
	err := c.Object(bluez, "/").CallWithContext(ctx, objects+".GetManagedObjects", 0).Store(&all)
	return all, err
}

func blueAdapter(all inventory) (dbus.ObjectPath, error) {
	var paths []string
	for path, v := range all {
		if v[adapterIF]["Powered"].Value() == true {
			paths = append(paths, string(path))
		}
	}
	if len(paths) == 0 {
		return "", fmt.Errorf("%w: no powered BlueZ adapter", ErrBluetooth)
	}
	sort.Strings(paths)
	return dbus.ObjectPath(paths[0]), nil
}

func blueStop(obj dbus.BusObject, method string) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	obj.CallWithContext(ctx, method, 0)
}

func nativeScan(ctx context.Context, visit func(Device)) error {
	c, signals, err := blueBus(ctx, true)
	if err != nil {
		return err
	}
	defer c.Close()
	all, err := snapshot(ctx, c)
	if err != nil {
		return err
	}
	path, err := blueAdapter(all)
	if err != nil {
		return err
	}
	a := c.Object(bluez, path)
	filter := props{"Transport": dbus.MakeVariant("le"), "DuplicateData": dbus.MakeVariant(true)}
	if err = a.CallWithContext(ctx, adapterIF+".SetDiscoveryFilter", 0, filter).Err; err != nil {
		return err
	}
	if err = a.CallWithContext(ctx, adapterIF+".StartDiscovery", 0).Err; err != nil {
		return err
	}
	defer blueStop(a, adapterIF+".StopDiscovery")
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case sig, ok := <-signals:
			if !ok {
				return ErrBluetooth
			}
			var id dbus.ObjectPath
			var p props
			switch sig.Name {
			case objects + ".InterfacesAdded":
				var v map[string]props
				if dbus.Store(sig.Body, &id, &v) != nil {
					continue
				}
				p = v[deviceIF]
			case properties + ".PropertiesChanged":
				var iface string
				var invalid []string
				if dbus.Store(sig.Body, &iface, &p, &invalid) != nil {
					continue
				}
				if sig.Path == path && iface == adapterIF && (p["Powered"].Value() == false || p["Discovering"].Value() == false) {
					return ErrBluetooth
				}
				if iface != deviceIF {
					continue
				}
				id = sig.Path
			default:
				continue
			}
			if p == nil || !strings.HasPrefix(string(id), string(path)+"/dev_") {
				continue
			}
			// A cached entry alone cannot prove the reader is advertising.
			if all[id] == nil {
				all[id] = make(map[string]props)
			}
			if all[id][deviceIF] == nil {
				all[id][deviceIF] = props{}
			}
			device := all[id][deviceIF]
			for k, v := range p {
				device[k] = v
			}
			addr, _ := device["Address"].Value().(string)
			name, _ := device["Name"].Value().(string)
			if name == "" {
				name, _ = device["Alias"].Value().(string)
			}
			rssi, _ := device["RSSI"].Value().(int16)
			visit(Device{ID: addr, Name: name, RSSI: rssi})
		}
	}
}

func blueChars(all inventory, dev dbus.ObjectPath) ([4]dbus.ObjectPath, int, error) {
	var chars [4]dbus.ObjectPath
	for path, obj := range all {
		s := obj[serviceIF]
		uuid, _ := s["UUID"].Value().(string)
		if s["Device"].Value() == dev && strings.EqualFold(uuid, service(0)) {
			chars[0] = path
			break
		}
	}
	if chars[0] == "" {
		return chars, 0, errors.New("missing ACS service")
	}
	for path, obj := range all {
		ch := obj[charIF]
		if ch["Service"].Value() != chars[0] {
			continue
		}
		uuid, _ := ch["UUID"].Value().(string)
		for i := 1; i <= 3; i++ {
			if strings.EqualFold(uuid, service(i)) {
				chars[i] = path
			}
		}
	}
	for _, p := range chars {
		if p == "" {
			return chars, 0, errors.New("missing ACS characteristic")
		}
	}
	// Older BlueZ versions omit MTU. In that case propagate WriteValue errors.
	mtu, _ := all[chars[1]][charIF]["MTU"].Value().(uint16)
	return chars, payloadSize(mtu), nil
}

func nativeConnect(ctx context.Context, d Device, l *link, run func() error) error {
	c, signals, err := blueBus(ctx, false)
	if err != nil {
		return err
	}
	defer c.Close()
	all, err := snapshot(ctx, c)
	if err != nil {
		return err
	}
	adapter, err := blueAdapter(all)
	if err != nil {
		return err
	}
	var path dbus.ObjectPath
	for k, obj := range all {
		if obj[deviceIF]["Address"].Value() == d.ID && obj[deviceIF]["Adapter"].Value() == adapter {
			path = k
			break
		}
	}
	if path == "" {
		return ErrUnavailable
	}
	dev := c.Object(bluez, path)
	if all[path][deviceIF]["Connected"].Value() != true {
		defer blueStop(dev, deviceIF+".Disconnect")
		if err = dev.CallWithContext(ctx, deviceIF+".Connect", 0).Err; err != nil {
			return err
		}
	}
	for {
		all, err = snapshot(ctx, c)
		if err != nil {
			return err
		}
		if all[path][deviceIF]["ServicesResolved"].Value() == true {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	chars, capacity, err := blueChars(all, path)
	if err != nil {
		return err
	}
	l.capacity = capacity
	// Subscribe before StartNotify. Join the receiver before releasing the bus.
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case sig, ok := <-signals:
				if !ok {
					l.disconnected()
					return
				}
				var iface string
				var p props
				var invalid []string
				if sig.Name != properties+".PropertiesChanged" || dbus.Store(sig.Body, &iface, &p, &invalid) != nil {
					continue
				}
				if sig.Path == path && iface == deviceIF && p["Connected"].Value() == false {
					l.disconnected()
					return
				}
				if iface != charIF {
					continue
				}
				data, ok := p["Value"].Value().([]byte)
				if !ok {
					continue
				}
				for i := 2; i <= 3; i++ {
					if sig.Path == chars[i] {
						l.receive(i, data)
					}
				}
			}
		}
	}()
	defer func() { close(stop); <-done }()
	for _, p := range chars[2:] {
		ch := c.Object(bluez, p)
		if err = ch.CallWithContext(ctx, charIF+".StartNotify", 0).Err; err != nil {
			return err
		}
		defer blueStop(ch, charIF+".StopNotify")
	}
	tx := c.Object(bluez, chars[1])
	l.write = func(ctx context.Context, data []byte) (int, error) {
		err := tx.CallWithContext(ctx, charIF+".WriteValue", 0, data, props{"type": dbus.MakeVariant("command")}).Err
		if err != nil {
			return 0, err
		}
		return len(data), nil
	}
	return run()
}
