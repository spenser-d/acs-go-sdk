package reader

import (
	"bytes"
	"errors"
	"syscall"
	"testing"
	"unsafe"

	"github.com/go-ole/go-ole"
	gatt "github.com/saltosystems/winrt-go/windows/devices/bluetooth/genericattributeprofile"
	"github.com/saltosystems/winrt-go/windows/foundation"
	"github.com/saltosystems/winrt-go/windows/storage/streams"
)

func TestWinRTStatus(t *testing.T) {
	if checkGATT(gatt.GattCommunicationStatusSuccess, nil) != nil {
		t.Fatal("success rejected")
	}
	if !errors.Is(checkGATT(gatt.GattCommunicationStatusAccessDenied, nil), ErrPermission) {
		t.Fatal("permission error lost")
	}
	if winUUID(1).Data1 != 0x3971 || winUUID(2) == winUUID(3) {
		t.Fatal("invalid ACS UUID")
	}
}

func TestWinRTFailureClassification(t *testing.T) {
	for hr, want := range map[uintptr]error{ole.E_ACCESSDENIED: ErrPermission, ole.E_NOINTERFACE: ErrUnsupported} {
		cause := ole.NewError(hr)
		err := winError(cause)
		if !errors.Is(err, want) || !errors.Is(err, cause) || winError(err) != err {
			t.Fatal(err)
		}
	}
}

// Exercise the system calling convention without a Bluetooth adapter.
func TestWinRTEventToken(t *testing.T) {
	var table [22]uintptr
	table[0] = syscall.NewCallback(func(self unsafe.Pointer, _ *ole.GUID, out *unsafe.Pointer) uintptr {
		*out = self
		return 0
	})
	table[2] = syscall.NewCallback(func(_ uintptr) uintptr { return 1 })
	var got uint64
	if unsafe.Sizeof(uintptr(0)) == 4 {
		table[21] = syscall.NewCallback(func(_, low, high uintptr) uintptr {
			got = uint64(low) | uint64(high)<<32
			return 0
		})
	} else {
		table[21] = syscall.NewCallback(func(_, value uintptr) uintptr {
			got = uint64(value)
			return 0
		})
	}
	obj := &ole.IUnknown{RawVTable: (*interface{})(unsafe.Pointer(&table))}
	token := foundation.EventRegistrationToken{Value: 0x123456789abcdef}
	if err := winRemove(obj, gatt.GUIDiGattCharacteristic, removeChanged, token); err != nil || got != uint64(token.Value) {
		t.Fatal(got, err)
	}
}

func TestWinRTBufferRoundTrip(t *testing.T) {
	finish, err := apartment()
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	w, err := streams.NewDataWriter()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Release()
	defer func() { _ = w.Close() }()
	want := []byte{0x55, 0, 1, 0xff, 0xaa}
	if err = w.WriteBytes(uint32(len(want)), want); err != nil {
		t.Fatal(err)
	}
	buf, err := w.DetachBuffer()
	if err != nil {
		t.Fatal(err)
	}
	defer buf.Release()
	got, err := winReadBuffer(buf)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal(got, err)
	}
}
