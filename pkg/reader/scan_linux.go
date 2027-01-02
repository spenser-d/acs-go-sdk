package reader

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	busName    = "org.freedesktop.DBus"
)

type props = map[string]dbus.Variant
type inventory = map[dbus.ObjectPath]map[string]props

// Use a private bus per operation. Closing it also retires all match rules
// and the caller's BlueZ discovery/notification ownership on error paths.
func blueBus(ctx context.Context) (*dbus.Conn, chan *dbus.Signal, error) {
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
		_ = c.Close()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fmt.Errorf("%w: %w", ErrBluetooth, err)
	}
	ch := make(chan *dbus.Signal, 64)
	c.Signal(ch)
	for _, rule := range [][]dbus.MatchOption{
		{dbus.WithMatchSender(bluez), dbus.WithMatchInterface(properties)},
		{dbus.WithMatchSender(bluez), dbus.WithMatchInterface(objects)},
		{dbus.WithMatchSender(busName), dbus.WithMatchInterface(busName), dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, bluez)},
	} {
		if err = c.AddMatchSignalContext(ctx, rule...); err != nil {
			_ = c.Close()
			return nil, nil, blueError(err)
		}
	}
	return c, ch, nil
}

func blueError(err error) error {
	var e dbus.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Name {
	case busName + ".Error.AccessDenied", bluez + ".Error.NotAuthorized":
		return fmt.Errorf("%w: %w", ErrPermission, err)
	case busName + ".Error.ServiceUnknown", busName + ".Error.NameHasNoOwner", bluez + ".Error.NotReady":
		return fmt.Errorf("%w: %w", ErrBluetooth, err)
	case busName + ".Error.UnknownObject", bluez + ".Error.NotConnected", bluez + ".Error.InProgress":
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return err
}

func snapshot(ctx context.Context, c *dbus.Conn) (inventory, dbus.Sequence, error) {
	var all inventory
	call := c.Object(bluez, "/").CallWithContext(ctx, objects+".GetManagedObjects", 0)
	err := call.Store(&all)
	return all, call.ResponseSequence, blueError(err)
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
	c, signals, err := blueBus(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	all, initial, err := snapshot(ctx, c)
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
		return blueError(err)
	}
	if err = a.CallWithContext(ctx, adapterIF+".StartDiscovery", 0).Err; err != nil {
		return blueError(err)
	}
	defer blueStop(a, adapterIF+".StopDiscovery")
	scan := blueDiscovery{adapter: path, all: all, seen: make(map[dbus.ObjectPath]bool)}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case sig, ok := <-signals:
			if !ok {
				return ErrBluetooth
			}
			if sig.Sequence <= initial {
				continue
			}
			if err := scan.update(sig, visit); err != nil {
				return err
			}
		}
	}
}

type blueDiscovery struct {
	adapter dbus.ObjectPath
	all     inventory
	seen    map[dbus.ObjectPath]bool
}

func blueServiceLost(sig *dbus.Signal) bool {
	return sig.Name == busName+".NameOwnerChanged" && len(sig.Body) == 3 && sig.Body[0] == bluez && sig.Body[1] != ""
}

// BlueZ can send the name separately from the advertisement. A cached
// name and RSSI plus an unrelated change (e.g. Connected=false) do not
// establish that the reader is still advertising.
func (s *blueDiscovery) update(sig *dbus.Signal, visit func(Device)) error {
	if blueServiceLost(sig) {
		return ErrBluetooth
	}
	var id dbus.ObjectPath
	var p props
	var invalid []string
	switch sig.Name {
	case objects + ".InterfacesRemoved":
		var removed []string
		if dbus.Store(sig.Body, &id, &removed) == nil {
			if id == s.adapter && slices.Contains(removed, adapterIF) {
				return ErrBluetooth
			}
			if slices.Contains(removed, deviceIF) {
				delete(s.all, id)
				delete(s.seen, id)
			}
		}
		return nil
	case objects + ".InterfacesAdded":
		var v map[string]props
		if dbus.Store(sig.Body, &id, &v) != nil {
			return nil
		}
		p = v[deviceIF]
	case properties + ".PropertiesChanged":
		var iface string
		if dbus.Store(sig.Body, &iface, &p, &invalid) != nil {
			return nil
		}
		if sig.Path == s.adapter && iface == adapterIF && (p["Powered"].Value() == false || p["Discovering"].Value() == false) {
			return ErrBluetooth
		}
		if iface != deviceIF {
			return nil
		}
		id = sig.Path
	default:
		return nil
	}
	if p == nil || !strings.HasPrefix(string(id), string(s.adapter)+"/dev_") {
		return nil
	}
	if s.all[id] == nil {
		s.all[id] = make(map[string]props)
	}
	if s.all[id][deviceIF] == nil {
		s.all[id][deviceIF] = props{}
	}
	device := s.all[id][deviceIF]
	for _, k := range invalid {
		delete(device, k)
		if k == "RSSI" {
			delete(s.seen, id)
		}
	}
	for k, v := range p {
		device[k] = v
		switch k {
		case "RSSI", "ManufacturerData", "ServiceData", "AdvertisingData":
			s.seen[id] = true
		}
	}
	if !s.seen[id] {
		return nil
	}
	addr, _ := device["Address"].Value().(string)
	name, _ := device["Name"].Value().(string)
	if name == "" {
		name, _ = device["Alias"].Value().(string)
	}
	rssi, _ := device["RSSI"].Value().(int16)
	if addr != "" && name != "" {
		visit(Device{ID: addr, Name: name, RSSI: rssi})
	}
	return nil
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
	if flags, ok := all[chars[1]][charIF]["Flags"].Value().([]string); ok && !slices.Contains(flags, "write-without-response") {
		return chars, 0, fmt.Errorf("%w: missing write without response", ErrUnsupported)
	}
	// Older BlueZ versions omit MTU. In that case propagate WriteValue errors.
	mtu, _ := all[chars[1]][charIF]["MTU"].Value().(uint16)
	return chars, payloadSize(mtu), nil
}

func nativeConnect(ctx context.Context, d Device, l *link, run func() error) error {
	c, signals, err := blueBus(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	all, _, err := snapshot(ctx, c)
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
		if err := ctx.Err(); err != nil {
			return err
		}
		if err = dev.CallWithContext(ctx, deviceIF+".Connect", 0).Err; err != nil {
			// Disconnect also cancels a pending Connect. Never issue it on
			// a rejected call, e.g. when another client is connecting.
			if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
				blueStop(dev, deviceIF+".Disconnect")
			}
			return blueError(err)
		}
		defer blueStop(dev, deviceIF+".Disconnect")
	}
	var resolved dbus.Sequence
	for {
		all, resolved, err = snapshot(ctx, c)
		if err != nil {
			return err
		}
		if all[path][deviceIF]["Connected"].Value() != true {
			return ErrUnavailable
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
				// Ignore changes superseded by the service snapshot, including
				// notifications from an earlier connection to this same path.
				if !ok || sig.Sequence > resolved && !blueSignal(sig, path, adapter, chars, l) {
					l.disconnected()
					return
				}
			}
		}
	}()
	defer func() { close(stop); <-done }()
	for _, p := range chars[2:] {
		ch := c.Object(bluez, p)
		if err = ch.CallWithContext(ctx, charIF+".StartNotify", 0).Err; err != nil {
			return blueError(err)
		}
		defer blueStop(ch, charIF+".StopNotify")
	}
	tx := c.Object(bluez, chars[1])
	l.write = func(ctx context.Context, data []byte) (int, error) {
		err := tx.CallWithContext(ctx, charIF+".WriteValue", 0, data, props{"type": dbus.MakeVariant("command")}).Err
		if err != nil {
			return 0, blueError(err)
		}
		return len(data), nil
	}
	return run()
}

// Return false when a device, service, or subscription is lost. In
// particular an idle OpenBLE session must release the reader on daemon exit.
func blueSignal(sig *dbus.Signal, dev, adapter dbus.ObjectPath, chars [4]dbus.ObjectPath, l *link) bool {
	if blueServiceLost(sig) {
		return false
	}
	if sig.Name == objects+".InterfacesRemoved" {
		var id dbus.ObjectPath
		var removed []string
		if dbus.Store(sig.Body, &id, &removed) != nil {
			return true
		}
		switch id {
		case adapter:
			return !slices.Contains(removed, adapterIF)
		case dev:
			return !slices.Contains(removed, deviceIF)
		case chars[0]:
			return !slices.Contains(removed, serviceIF)
		case chars[1], chars[2], chars[3]:
			return !slices.Contains(removed, charIF)
		}
	}
	var iface string
	var p props
	var invalid []string
	if sig.Name != properties+".PropertiesChanged" || dbus.Store(sig.Body, &iface, &p, &invalid) != nil {
		return true
	}
	lost := func(k string) bool { return p[k].Value() == false || slices.Contains(invalid, k) }
	switch {
	case iface == adapterIF && sig.Path == adapter:
		return !lost("Powered")
	case iface == deviceIF && sig.Path == dev:
		return !lost("Connected") && !lost("ServicesResolved")
	case iface == charIF:
		for i := 2; i <= 3; i++ {
			if sig.Path == chars[i] {
				if lost("Notifying") {
					return false
				}
				if data, ok := p["Value"].Value().([]byte); ok {
					l.receive(i, data)
				}
			}
		}
	}
	return true
}
