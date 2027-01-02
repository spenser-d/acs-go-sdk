package reader

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/spenser-d/acs-go-sdk/internal/acs"
)

// Run the real D-Bus transport against a private bus. The test never uses
// the system's Bluetooth daemon, adapters, or cards.
func privateBlueZ(t *testing.T) *dbus.Conn {
	t.Helper()
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is required for the private BlueZ test")
	}
	socket := filepath.Join(t.TempDir(), "bus")
	addr := "unix:path=" + socket
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, daemon, "--session", "--nofork", "--nopidfile", "--address="+addr, "--print-address=1")
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", addr)
	c, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if reply, err := c.RequestName(bluez, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatal(reply, err)
	}
	return c
}

func TestBlueZPrivateBus(t *testing.T) {
	c := privateBlueZ(t)
	const adapter dbus.ObjectPath = "/org/bluez/hci0"
	const dev = adapter + "/dev_AA"
	const srv = dev + "/service0001"
	const addr = "AA:BB:CC:DD:EE:FF"
	chars := [4]dbus.ObjectPath{srv, srv + "/tx", srv + "/rx", srv + "/events"}
	var connected, reject atomic.Bool
	var subscriptions, disconnects, scans atomic.Int32
	export := func(path dbus.ObjectPath, iface string, methods map[string]any) {
		t.Helper()
		if err := c.ExportMethodTable(methods, path, iface); err != nil {
			t.Fatal(err)
		}
	}
	emit := func(path dbus.ObjectPath, iface string, change props) *dbus.Error {
		if err := c.Emit(path, properties+".PropertiesChanged", iface, change, []string{}); err != nil {
			return dbus.MakeFailedError(err)
		}
		return nil
	}
	export("/", objects, map[string]any{
		"GetManagedObjects": func() (inventory, *dbus.Error) {
			ready := dbus.MakeVariant(connected.Load())
			all := inventory{
				adapter: {adapterIF: {"Powered": dbus.MakeVariant(true)}},
				dev: {deviceIF: {
					"Adapter": dbus.MakeVariant(adapter), "Address": dbus.MakeVariant(addr),
					"Name": dbus.MakeVariant("ACR1555U"), "Connected": ready, "ServicesResolved": ready,
				}},
				srv: {serviceIF: {"Device": dbus.MakeVariant(dev), "UUID": dbus.MakeVariant(service(0))}},
			}
			for i := 1; i <= 3; i++ {
				all[chars[i]] = map[string]props{charIF: {
					"Service": dbus.MakeVariant(srv), "UUID": dbus.MakeVariant(service(i)), "MTU": dbus.MakeVariant(uint16(27)),
				}}
			}
			return all, nil
		},
	})
	export(adapter, adapterIF, map[string]any{
		"SetDiscoveryFilter": func(props) *dbus.Error { return nil },
		"StartDiscovery": func() *dbus.Error {
			scans.Add(1)
			return emit(dev, deviceIF, props{"RSSI": dbus.MakeVariant(int16(-55))})
		},
		"StopDiscovery": func() *dbus.Error { scans.Add(-1); return nil },
	})
	export(dev, deviceIF, map[string]any{
		"Connect": func() *dbus.Error {
			if reject.Load() {
				return dbus.NewError(bluez+".Error.InProgress", nil)
			}
			connected.Store(true)
			return nil
		},
		"Disconnect": func() *dbus.Error {
			disconnects.Add(1)
			connected.Store(false)
			return nil
		},
	})
	for _, path := range chars[2:] {
		export(path, charIF, map[string]any{
			"StartNotify": func() *dbus.Error { subscriptions.Add(1); return nil },
			"StopNotify":  func() *dbus.Error { subscriptions.Add(-1); return nil },
		})
	}
	export(chars[1], charIF, map[string]any{
		"WriteValue": func(p []byte, options props) *dbus.Error {
			if len(p) < 19 || options["type"].Value() != "command" || subscriptions.Load() != 2 {
				return dbus.NewError(bluez+".Error.Failed", nil)
			}
			typ := byte(0x80)
			var data []byte
			switch p[7] {
			case acs.Status:
				typ = 0x81
			case acs.Transfer:
				data = []byte{0, 1, 2, 3, 0x90, 0}
			}
			reply := acs.Frame(typ, p[5], p[5], data)
			return emit(chars[2], charIF, props{"Value": dbus.MakeVariant(reply)})
		},
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	reject.Store(true)
	if _, err := ReadBLE(ctx, addr); !errors.Is(err, ErrUnavailable) || disconnects.Load() != 0 {
		t.Fatal("rejected connect", err, disconnects.Load())
	}
	reject.Store(false)
	if uid, err := ReadBLE(ctx, addr); err != nil || uid != "00010203" {
		t.Fatal("one-shot read", err)
	}
	if connected.Load() || disconnects.Load() != 1 || subscriptions.Load() != 0 || scans.Load() != 0 {
		t.Fatal("incomplete teardown", disconnects.Load(), subscriptions.Load(), scans.Load())
	}
}
