package reader

import (
	"errors"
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
}
