package reader

import (
	"context"
	"fmt"
	"net"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/saltosystems/winrt-go"
	"github.com/saltosystems/winrt-go/windows/devices/bluetooth"
	adv "github.com/saltosystems/winrt-go/windows/devices/bluetooth/advertisement"
	gatt "github.com/saltosystems/winrt-go/windows/devices/bluetooth/genericattributeprofile"
	"github.com/saltosystems/winrt-go/windows/foundation"
	"github.com/saltosystems/winrt-go/windows/storage/streams"
	"github.com/spenser-d/acs-go-sdk/internal/acs"
	"golang.org/x/sys/windows"
)

// Balance every successful RoInitialize, including S_FALSE, on its own thread.
func apartment() (func(), error) {
	dll := windows.NewLazySystemDLL("combase.dll")
	initialize, uninit := dll.NewProc("RoInitialize"), dll.NewProc("RoUninitialize")
	if err := initialize.Find(); err != nil {
		return nil, err
	}
	if err := uninit.Find(); err != nil {
		return nil, err
	}
	runtime.LockOSThread()
	hr, _, _ := initialize.Call(1)
	if int32(hr) < 0 {
		runtime.UnlockOSThread()
		return nil, ole.NewError(hr)
	}
	return func() {
		_, _, _ = uninit.Call()
		runtime.UnlockOSThread()
	}, nil
}

func handler(sender, args string, fn func(unsafe.Pointer)) *foundation.TypedEventHandler {
	id := winrt.ParameterizedInstanceGUID(foundation.GUIDTypedEventHandler, sender, args)
	return foundation.NewTypedEventHandler(ole.NewGUID(id), func(_ *foundation.TypedEventHandler, _, p unsafe.Pointer) {
		if p != nil {
			fn(p)
		}
	})
}

// Only the scanner's owner calls Start, Stop or Release. Callbacks just
// deliver observations. An aborted watcher cannot strand a channel receive.
func nativeScan(ctx context.Context, visit func(Device)) (err error) {
	defer func() { err = winError(err) }()
	finish, err := apartment()
	if err != nil {
		return err
	}
	defer finish()
	w, err := adv.NewBluetoothLEAdvertisementWatcher()
	if err != nil {
		return err
	}
	defer w.Release()
	if err = w.SetScanningMode(adv.BluetoothLEScanningModeActive); err != nil {
		return err
	}
	h := handler(adv.SignatureBluetoothLEAdvertisementWatcher, adv.SignatureBluetoothLEAdvertisementReceivedEventArgs, func(p unsafe.Pointer) {
		a := (*adv.BluetoothLEAdvertisementReceivedEventArgs)(p)
		payload, e := a.GetAdvertisement()
		if e != nil || payload == nil {
			return
		}
		defer payload.Release()
		name, e := payload.GetLocalName()
		if e != nil || name == "" {
			return
		}
		addr, e := a.GetBluetoothAddress()
		if e != nil {
			return
		}
		mac := make(net.HardwareAddr, 6)
		for i := range mac {
			mac[5-i] = byte(addr >> (8 * i))
		}
		rssi, _ := a.GetRawSignalStrengthInDBm()
		visit(Device{ID: strings.ToUpper(mac.String()), Name: name, RSSI: rssi})
	})
	// Release via the COM vtable so winrt-go also retires the delegate
	// from its native callback registry on the last reference.
	defer h.IUnknown.Release()
	tok, err := w.AddReceived(h)
	if err != nil {
		return err
	}
	defer func() { _ = winRemove(&w.IUnknown, adv.GUIDiBluetoothLEAdvertisementWatcher, removeReceived, tok) }()
	if err = w.Start(); err != nil {
		return err
	}
	defer func() { _ = w.Stop() }()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			st, e := w.GetStatus()
			if e != nil {
				return e
			}
			if st == adv.BluetoothLEAdvertisementWatcherStatusAborted || st == adv.BluetoothLEAdvertisementWatcherStatusStopped {
				return ErrBluetooth
			}
		}
	}
}

// Poll the status interface instead of registering a completion callback
// whose lifetime could exceed the operation. Cancel is a request to WinRT.
func await(ctx context.Context, op *foundation.IAsyncOperation) error {
	var info *foundation.IAsyncInfo
	if err := op.PutQueryInterface(ole.NewGUID(foundation.GUIDIAsyncInfo), &info); err != nil {
		return err
	}
	defer info.Release()
	for {
		if ctx.Err() != nil {
			_ = info.Cancel()
			return ctx.Err()
		}
		st, err := info.GetStatus()
		if err != nil {
			return err
		}
		if st != foundation.AsyncStatusStarted {
			if st == foundation.AsyncStatusCanceled {
				return context.Canceled
			}
			return nil
		}
		select {
		case <-ctx.Done():
			_ = info.Cancel()
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func winObject[T any](ctx context.Context, op *foundation.IAsyncOperation) (*T, error) {
	if op == nil {
		return nil, ErrUnavailable
	}
	defer op.Release()
	if err := await(ctx, op); err != nil {
		return nil, err
	}
	value, err := op.GetResults()
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, ErrUnavailable
	}
	return (*T)(value), nil
}

func checkGATT(code gatt.GattCommunicationStatus, err error) error {
	if err != nil {
		return err
	}
	if code == gatt.GattCommunicationStatusSuccess {
		return nil
	}
	if code == gatt.GattCommunicationStatusAccessDenied {
		return ErrPermission
	}
	return fmt.Errorf("%w: GATT status %d", ErrUnavailable, code)
}

func winStatus(ctx context.Context, op *foundation.IAsyncOperation) error {
	if op == nil {
		return ErrUnavailable
	}
	defer op.Release()
	if err := await(ctx, op); err != nil {
		return err
	}
	// This specialization returns a 32-bit enum. The generated GetResults
	// targets object pointers, which must never contain a small integer.
	var code gatt.GattCommunicationStatus
	hr, _, _ := syscall.SyscallN(op.VTable().GetResults, uintptr(unsafe.Pointer(op)), uintptr(unsafe.Pointer(&code)))
	if int32(hr) < 0 {
		return ole.NewError(hr)
	}
	return checkGATT(code, nil)
}

func winService(ctx context.Context, dev *bluetooth.BluetoothLEDevice) (*gatt.GattDeviceService, error) {
	op, err := dev.GetGattServicesWithCacheModeAsync(bluetooth.BluetoothCacheModeUncached)
	if err != nil {
		return nil, err
	}
	result, err := winObject[gatt.GattDeviceServicesResult](ctx, op)
	if err != nil {
		return nil, err
	}
	defer result.Release()
	if err = checkGATT(result.GetStatus()); err != nil {
		return nil, err
	}
	list, err := result.GetServices()
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, ErrUnavailable
	}
	defer list.Release()
	count, err := list.GetSize()
	if err != nil {
		return nil, err
	}
	for i := uint32(0); i < count; i++ {
		raw, e := list.GetAt(i)
		if e != nil {
			return nil, e
		}
		if raw == nil {
			continue
		}
		srv := (*gatt.GattDeviceService)(raw)
		uuid, e := srv.GetUuid()
		if e == nil && windows.GUID(uuid) == winUUID(0) {
			return srv, nil
		}
		_ = srv.Close()
		srv.Release()
		if e != nil {
			return nil, e
		}
	}
	return nil, fmt.Errorf("%w: ACS service missing", ErrUnavailable)
}

func winUUID(n int) windows.GUID {
	id, _ := windows.GUIDFromString("{" + service(n) + "}")
	return id
}

func winChars(ctx context.Context, srv *gatt.GattDeviceService, chars *[4]*gatt.GattCharacteristic) error {
	if err := winRequire(&srv.IUnknown, gatt.GUIDiGattDeviceService3); err != nil {
		return err
	}
	op, err := srv.GetCharacteristicsWithCacheModeAsync(bluetooth.BluetoothCacheModeUncached)
	if err != nil {
		return err
	}
	result, err := winObject[gatt.GattCharacteristicsResult](ctx, op)
	if err != nil {
		return err
	}
	defer result.Release()
	if err = checkGATT(result.GetStatus()); err != nil {
		return err
	}
	list, err := result.GetCharacteristics()
	if err != nil {
		return err
	}
	if list == nil {
		return ErrUnavailable
	}
	defer list.Release()
	count, err := list.GetSize()
	if err != nil {
		return err
	}
	for i := uint32(0); i < count; i++ {
		raw, e := list.GetAt(i)
		if e != nil {
			return e
		}
		if raw == nil {
			continue
		}
		ch := (*gatt.GattCharacteristic)(raw)
		uuid, e := ch.GetUuid()
		if e != nil {
			ch.Release()
			return e
		}
		for n := 1; n <= 3; n++ {
			if chars[n] == nil && windows.GUID(uuid) == winUUID(n) {
				chars[n] = ch
				ch = nil
				break
			}
		}
		if ch != nil {
			ch.Release()
		}
	}
	for _, c := range chars[1:] {
		if c == nil {
			return fmt.Errorf("%w: ACS characteristic missing", ErrUnavailable)
		}
	}
	props, err := chars[1].GetCharacteristicProperties()
	if err != nil {
		return err
	}
	if props&gatt.GattCharacteristicPropertiesWriteWithoutResponse == 0 {
		return fmt.Errorf("%w: missing write without response", ErrUnsupported)
	}
	return nil
}

func winReceive(p unsafe.Pointer) ([]byte, error) {
	buf, err := (*gatt.GattValueChangedEventArgs)(p).GetCharacteristicValue()
	if err != nil {
		return nil, err
	}
	if buf == nil {
		return nil, ErrUnavailable
	}
	defer buf.Release()
	return winReadBuffer(buf)
}

func winReadBuffer(buf *streams.IBuffer) ([]byte, error) {
	n, err := buf.GetLength()
	if err != nil {
		return nil, err
	}
	if n == 0 || n > acs.MaxFrame {
		return nil, ErrUnavailable
	}
	r, err := winFromObject[streams.DataReader]("Windows.Storage.Streams.DataReader", streams.GUIDiDataReaderStatics, unsafe.Pointer(buf))
	if err != nil {
		return nil, err
	}
	defer r.Release()
	return r.ReadBytes(n)
}

func winSubscribe(ctx context.Context, c *gatt.GattCharacteristic, l *link, index int) (func(), error) {
	prop, err := c.GetCharacteristicProperties()
	if err != nil {
		return nil, err
	}
	mode := gatt.GattClientCharacteristicConfigurationDescriptorValueNotify
	if prop&gatt.GattCharacteristicPropertiesNotify == 0 {
		if prop&gatt.GattCharacteristicPropertiesIndicate == 0 {
			return nil, ErrUnavailable
		}
		mode = gatt.GattClientCharacteristicConfigurationDescriptorValueIndicate
	}
	h := handler(gatt.SignatureGattCharacteristic, gatt.SignatureGattValueChangedEventArgs, func(p unsafe.Pointer) {
		data, e := winReceive(p)
		if e != nil {
			l.disconnected()
			return
		}
		l.receive(index, data)
	})
	tok, err := c.AddValueChanged(h)
	if err != nil {
		h.IUnknown.Release()
		return nil, err
	}
	cleanup := func() {
		_ = winRemove(&c.IUnknown, gatt.GUIDiGattCharacteristic, removeChanged, tok)
		h.IUnknown.Release()
		off, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		op, e := c.WriteClientCharacteristicConfigurationDescriptorAsync(gatt.GattClientCharacteristicConfigurationDescriptorValueNone)
		if e == nil {
			_ = winStatus(off, op)
		}
	}
	op, err := c.WriteClientCharacteristicConfigurationDescriptorAsync(mode)
	if err == nil {
		err = winStatus(ctx, op)
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}

func winWrite(ctx context.Context, c *gatt.GattCharacteristic, data []byte) (int, error) {
	w, err := streams.NewDataWriter()
	if err != nil {
		return 0, err
	}
	defer w.Release()
	defer func() { _ = w.Close() }()
	if err = w.WriteBytes(uint32(len(data)), data); err != nil {
		return 0, err
	}
	buf, err := w.DetachBuffer()
	if err != nil {
		return 0, err
	}
	defer buf.Release()
	op, err := c.WriteValueWithOptionAsync(buf, gatt.GattWriteOptionWriteWithoutResponse)
	if err != nil {
		return 0, err
	}
	if err = winStatus(ctx, op); err != nil {
		return 0, err
	}
	return len(data), nil
}

func nativeConnect(ctx context.Context, d Device, l *link, run func() error) (err error) {
	defer func() { err = winError(err) }()
	mac, err := net.ParseMAC(d.ID)
	if err != nil || len(mac) != 6 {
		return ErrUnavailable
	}
	var address uint64
	for _, b := range mac {
		address = address<<8 | uint64(b)
	}
	finish, err := apartment()
	if err != nil {
		return err
	}
	defer finish()
	op, err := winFromAddress(address)
	if err != nil {
		return err
	}
	dev, err := winObject[bluetooth.BluetoothLEDevice](ctx, op)
	if err != nil {
		return err
	}
	defer dev.Release()
	defer func() { _ = dev.Close() }()
	if err = winRequire(&dev.IUnknown, bluetooth.GUIDiBluetoothLEDevice3, bluetooth.GUIDiBluetoothLEDevice4); err != nil {
		return err
	}
	id, err := dev.GetBluetoothDeviceId()
	if err != nil {
		return err
	}
	if id == nil {
		return ErrUnavailable
	}
	defer id.Release()
	op, err = winFromObject[foundation.IAsyncOperation]("Windows.Devices.Bluetooth.GenericAttributeProfile.GattSession", gatt.GUIDiGattSessionStatics, unsafe.Pointer(id))
	if err != nil {
		return err
	}
	session, err := winObject[gatt.GattSession](ctx, op)
	if err != nil {
		return err
	}
	defer session.Release()
	defer func() { _ = session.Close() }()
	if err = session.SetMaintainConnection(true); err != nil {
		return err
	}
	defer func() { _ = session.SetMaintainConnection(false) }()
	srv, err := winService(ctx, dev)
	if err != nil {
		return err
	}
	defer srv.Release()
	defer func() { _ = srv.Close() }()
	var chars [4]*gatt.GattCharacteristic
	defer func() {
		for _, ch := range chars {
			if ch != nil {
				ch.Release()
			}
		}
	}()
	if err = winChars(ctx, srv, &chars); err != nil {
		return err
	}
	// ConnectionStatusChanged has an optional, generally nil, event argument.
	// Use the borrowed sender, never the owner's device after teardown.
	iid := winrt.ParameterizedInstanceGUID(foundation.GUIDTypedEventHandler, bluetooth.SignatureBluetoothLEDevice, "cinterface(IInspectable)")
	h := foundation.NewTypedEventHandler(ole.NewGUID(iid), func(_ *foundation.TypedEventHandler, sender, _ unsafe.Pointer) {
		if sender == nil {
			l.disconnected()
			return
		}
		st, e := (*bluetooth.BluetoothLEDevice)(sender).GetConnectionStatus()
		if e != nil || st != bluetooth.BluetoothConnectionStatusConnected {
			l.disconnected()
		}
	})
	defer h.IUnknown.Release()
	tok, err := dev.AddConnectionStatusChanged(h)
	if err != nil {
		return err
	}
	defer func() { _ = winRemove(&dev.IUnknown, bluetooth.GUIDiBluetoothLEDevice, removeStatus, tok) }()
	for i := 2; i <= 3; i++ {
		closeSub, e := winSubscribe(ctx, chars[i], l, i)
		if e != nil {
			return e
		}
		defer closeSub()
	}
	mtu, err := session.GetMaxPduSize()
	if err != nil {
		return err
	}
	l.capacity = payloadSize(mtu)
	if l.capacity == 0 {
		return ErrWriteSize
	}
	l.write = func(ctx context.Context, data []byte) (int, error) {
		mtu, e := session.GetMaxPduSize()
		if e != nil {
			return 0, winError(e)
		}
		if max := payloadSize(mtu); len(data) > max {
			return 0, fmt.Errorf("%w: need %d bytes, have %d", ErrWriteSize, len(data), max)
		}
		n, e := winWrite(ctx, chars[1], data)
		return n, winError(e)
	}
	return run()
}
