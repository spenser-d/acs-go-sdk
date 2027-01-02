package reader

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/saltosystems/winrt-go/windows/devices/bluetooth"
	"github.com/saltosystems/winrt-go/windows/foundation"
)

// The pinned winrt-go generator passes input event tokens by address and
// leaves activation factories referenced. Keep the ABI fixes local to the
// affected methods. The slot numbers below are relative to IInspectable,
// in the order defined by each WinRT interface.
const (
	removeReceived = 14 // IBluetoothLEAdvertisementWatcher
	removeChanged  = 15 // IGattCharacteristic.RemoveValueChanged
	removeStatus   = 11 // IBluetoothLEDevice.RemoveConnectionStatusChanged
)

func winMethod(obj *ole.IUnknown, slot uintptr) uintptr {
	offset := unsafe.Sizeof(ole.IInspectableVtbl{}) + slot*unsafe.Sizeof(uintptr(0))
	return *(*uintptr)(unsafe.Add(unsafe.Pointer(obj.RawVTable), offset))
}

// A token is an Int64 passed by value, including the high word on x86.
func winRemove(obj *ole.IUnknown, iid string, slot uintptr, token foundation.EventRegistrationToken) error {
	itf, err := obj.QueryInterface(ole.NewGUID(iid))
	if err != nil {
		return err
	}
	defer itf.Release()
	method := winMethod(&itf.IUnknown, slot)
	var hr uintptr
	if unsafe.Sizeof(uintptr(0)) == 4 {
		hr, _, _ = syscall.SyscallN(method, uintptr(unsafe.Pointer(itf)), uintptr(token.Value), uintptr(token.Value>>32))
	} else {
		hr, _, _ = syscall.SyscallN(method, uintptr(unsafe.Pointer(itf)), uintptr(token.Value))
	}
	if int32(hr) < 0 {
		return ole.NewError(hr)
	}
	return nil
}

func winFromAddress(address uint64) (*foundation.IAsyncOperation, error) {
	f, err := ole.RoGetActivationFactory("Windows.Devices.Bluetooth.BluetoothLEDevice", ole.NewGUID(bluetooth.GUIDiBluetoothLEDeviceStatics))
	if err != nil {
		return nil, err
	}
	defer f.Release()
	method := winMethod(&f.IUnknown, 1) // FromBluetoothAddressAsync
	var op *foundation.IAsyncOperation
	var hr uintptr
	if unsafe.Sizeof(uintptr(0)) == 4 {
		hr, _, _ = syscall.SyscallN(method, uintptr(unsafe.Pointer(f)), uintptr(address), uintptr(address>>32), uintptr(unsafe.Pointer(&op)))
	} else {
		hr, _, _ = syscall.SyscallN(method, uintptr(unsafe.Pointer(f)), uintptr(address), uintptr(unsafe.Pointer(&op)))
	}
	if int32(hr) < 0 {
		return nil, ole.NewError(hr)
	}
	return op, nil
}

// Both IGattSessionStatics.FromDeviceIdAsync and IDataReaderStatics.FromBuffer
// are the first method, taking one object and returning an owned interface.
func winFromObject[T any](class, iid string, arg unsafe.Pointer) (*T, error) {
	f, err := ole.RoGetActivationFactory(class, ole.NewGUID(iid))
	if err != nil {
		return nil, err
	}
	defer f.Release()
	var out *T
	hr, _, _ := syscall.SyscallN(winMethod(&f.IUnknown, 0), uintptr(unsafe.Pointer(f)), uintptr(arg), uintptr(unsafe.Pointer(&out)))
	if int32(hr) < 0 {
		return nil, ole.NewError(hr)
	}
	if out == nil {
		return nil, ErrUnavailable
	}
	return out, nil
}

// Generated extension methods use MustQueryInterface. Probe optional
// interfaces first so older Windows versions return an error instead of panic.
func winRequire(obj *ole.IUnknown, ids ...string) error {
	for _, id := range ids {
		itf, err := obj.QueryInterface(ole.NewGUID(id))
		if err != nil {
			return winError(err)
		}
		itf.Release()
	}
	return nil
}

func winError(err error) error {
	if err == nil || errors.Is(err, ErrPermission) || errors.Is(err, ErrUnsupported) {
		return err
	}
	var e *ole.OleError
	if errors.As(err, &e) {
		switch uint32(e.Code()) {
		case ole.E_ACCESSDENIED:
			return fmt.Errorf("%w: %w", ErrPermission, err)
		case ole.E_NOINTERFACE, 0x80040154: // REGDB_E_CLASSNOTREG
			return fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
	}
	return err
}
