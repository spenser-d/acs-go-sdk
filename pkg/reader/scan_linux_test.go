package reader

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestBlueZInventory(t *testing.T) {
	const dev dbus.ObjectPath = "/org/bluez/hci1/dev_A"
	const srv dbus.ObjectPath = dev + "/service0001"
	all := inventory{
		"/org/bluez/hci0": {adapterIF: {"Powered": dbus.MakeVariant(false)}},
		"/org/bluez/hci1": {adapterIF: {"Powered": dbus.MakeVariant(true)}},
		srv:               {serviceIF: {"Device": dbus.MakeVariant(dev), "UUID": dbus.MakeVariant(service(0))}},
	}
	adapter, err := blueAdapter(all)
	if err != nil || adapter != "/org/bluez/hci1" {
		t.Fatal(adapter, err)
	}
	if _, err := blueAdapter(nil); !errors.Is(err, ErrBluetooth) {
		t.Fatal(err)
	}
	if _, _, err := blueChars(all, dev); err == nil {
		t.Fatal("accepted missing characteristics")
	}
	for i, name := range []string{"/tx", "/rx", "/event"} {
		all[srv+dbus.ObjectPath(name)] = map[string]props{charIF: {"Service": dbus.MakeVariant(srv), "UUID": dbus.MakeVariant(service(i + 1))}}
	}
	all[srv+"/tx"][charIF]["MTU"] = dbus.MakeVariant(uint16(23))
	chars, size, err := blueChars(all, dev)
	if err != nil || chars[1] != srv+"/tx" || chars[2] != srv+"/rx" || chars[3] != srv+"/event" || size != 20 {
		t.Fatal(chars, size, err)
	}
	if _, _, err := blueChars(all, "/another"); err == nil {
		t.Fatal("mixed GATT services between readers")
	}
	all[srv+"/tx"][charIF]["Flags"] = dbus.MakeVariant([]string{"write"})
	if _, _, err := blueChars(all, dev); !errors.Is(err, ErrUnsupported) {
		t.Fatal("accepted incompatible write mode", err)
	}
}

func blueChange(id dbus.ObjectPath, iface string, changed props, invalid ...string) *dbus.Signal {
	return &dbus.Signal{Path: id, Name: properties + ".PropertiesChanged", Body: []any{iface, changed, invalid}}
}

func TestBlueZDiscoveryNeedsFreshAdvertisement(t *testing.T) {
	const adapter dbus.ObjectPath = "/org/bluez/hci0"
	const dev = adapter + "/dev_AA"
	s := blueDiscovery{adapter, inventory{dev: {deviceIF: {
		"Address": dbus.MakeVariant("AA"), "Name": dbus.MakeVariant("ACR1555"), "RSSI": dbus.MakeVariant(int16(-61)),
	}}}, make(map[dbus.ObjectPath]bool)}
	var visited []Device
	visit := func(d Device) { visited = append(visited, d) }
	for _, sig := range []*dbus.Signal{
		blueChange(dev, deviceIF, props{"Connected": dbus.MakeVariant(false)}),
		blueChange(dev, deviceIF, props{"RSSI": dbus.MakeVariant(int16(-45))}, "Name"),
		blueChange(dev, deviceIF, props{"Name": dbus.MakeVariant("ACR1555U")}),
		blueChange(dev, deviceIF, props{}, "RSSI"),
		blueChange(dev, deviceIF, props{"Alias": dbus.MakeVariant("renamed")}),
		{Name: objects + ".InterfacesRemoved", Body: []any{dev, []string{deviceIF}}},
		blueChange(dev, deviceIF, props{"RSSI": dbus.MakeVariant(int16(-30))}),
		{Name: objects + ".InterfacesAdded", Body: []any{dev, map[string]props{deviceIF: {
			"Name": dbus.MakeVariant("ACR1555"), "Address": dbus.MakeVariant("BB"), "RSSI": dbus.MakeVariant(int16(-51)),
		}}}},
	} {
		if err := s.update(sig, visit); err != nil {
			t.Fatal(err)
		}
	}
	want := []Device{{ID: "AA", Name: "ACR1555U", RSSI: -45}, {ID: "BB", Name: "ACR1555", RSSI: -51}}
	if !slices.Equal(visited, want) {
		t.Fatal(visited)
	}
	if err := s.update(blueChange(adapter, adapterIF, props{"Powered": dbus.MakeVariant(false)}), visit); !errors.Is(err, ErrBluetooth) {
		t.Fatal(err)
	}
}

func TestBlueZSubscriptionLifetime(t *testing.T) {
	const adapter dbus.ObjectPath = "/org/bluez/hci0"
	const dev = adapter + "/dev_AA"
	chars := [4]dbus.ObjectPath{dev + "/svc", dev + "/tx", dev + "/rx", dev + "/ev"}
	l := newLink()
	value := props{"Value": dbus.MakeVariant([]byte{1, 2})}
	for _, sig := range []*dbus.Signal{
		blueChange("/other", charIF, value),
		blueChange("/other", deviceIF, props{"Connected": dbus.MakeVariant(false)}),
		blueChange(chars[2], charIF, value),
	} {
		if !blueSignal(sig, dev, adapter, chars, l) {
			t.Fatal("spurious disconnect")
		}
	}
	if len(l.replies) != 1 || !slices.Equal(<-l.replies, []byte{1, 2}) {
		t.Fatal("notification mismatch")
	}
	for _, sig := range []*dbus.Signal{
		blueChange(dev, deviceIF, props{"Connected": dbus.MakeVariant(false)}),
		blueChange(dev, deviceIF, props{}, "ServicesResolved"),
		blueChange(chars[3], charIF, props{"Notifying": dbus.MakeVariant(false)}),
		{Name: objects + ".InterfacesRemoved", Body: []any{chars[2], []string{charIF}}},
		{Name: busName + ".NameOwnerChanged", Body: []any{bluez, ":1.0", ""}},
	} {
		if blueSignal(sig, dev, adapter, chars, l) {
			t.Fatal("missed disconnect", sig)
		}
	}
}

func TestBlueZErrors(t *testing.T) {
	for name, want := range map[string]error{
		busName + ".Error.AccessDenied": ErrPermission,
		bluez + ".Error.NotAuthorized":  ErrPermission,
		bluez + ".Error.NotReady":       ErrBluetooth,
		bluez + ".Error.NotConnected":   ErrUnavailable,
	} {
		err := blueError(dbus.Error{Name: name})
		var original dbus.Error
		if !errors.Is(err, want) || !errors.As(err, &original) || original.Name != name {
			t.Fatal(name, err)
		}
	}
	if blueError(context.Canceled) != context.Canceled {
		t.Fatal("lost context error")
	}
}
