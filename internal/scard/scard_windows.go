package scard

import (
	"errors"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Resolve only on USB use. Missing exports must not break BLE-only programs.
var (
	dll        = windows.NewLazySystemDLL("winscard.dll")
	establish  = dll.NewProc("SCardEstablishContext")
	release    = dll.NewProc("SCardReleaseContext")
	cancel     = dll.NewProc("SCardCancel")
	list       = dll.NewProc("SCardListReadersW")
	observe    = dll.NewProc("SCardGetStatusChangeW")
	connect    = dll.NewProc("SCardConnectW")
	disconnect = dll.NewProc("SCardDisconnect")
	transmit   = dll.NewProc("SCardTransmit")
)

type Context struct{ handle uintptr }

func EstablishContext() (*Context, error) {
	for _, proc := range []*windows.LazyProc{establish, release, cancel, list, observe, connect, disconnect, transmit} {
		if err := proc.Find(); err != nil {
			return nil, err
		}
	}
	c := new(Context)
	r, _, _ := establish.Call(2, 0, 0, uintptr(unsafe.Pointer(&c.handle)))
	return c, status(uint32(r))
}

func (c *Context) Release() { release.Call(c.handle) }
func (c *Context) Cancel()  { cancel.Call(c.handle) }
func (c *Context) ListReaders() ([]string, error) {
	var n uint32
	r, _, _ := list.Call(c.handle, 0, 0, uintptr(unsafe.Pointer(&n)))
	if err := status(uint32(r)); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	if n > 1<<20 {
		return nil, errSize
	}
	buf := make([]uint16, n)
	r, _, _ = list.Call(c.handle, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if err := status(uint32(r)); err != nil {
		return nil, err
	}
	if n > uint32(len(buf)) {
		return nil, errSize
	}
	var names []string
	start := 0
	for i, u := range buf[:n] {
		if u == 0 {
			if start == i {
				break
			}
			names = append(names, windows.UTF16ToString(buf[start:i]))
			start = i + 1
		}
	}
	return names, nil
}

// SCARD_READERSTATEW stores a pointer to a caller-owned UTF-16 buffer.
type readerState struct {
	name           *uint16
	user           uintptr
	current, event StateFlag
	size           uint32
	atr            [36]byte
}

func (c *Context) Status(id string, current StateFlag, wait time.Duration) (StateFlag, error) {
	name, err := windows.UTF16PtrFromString(id)
	if err != nil {
		return 0, err
	}
	var pin runtime.Pinner
	pin.Pin(name)
	defer pin.Unpin()
	slot := readerState{name: name, current: current}
	r, _, _ := observe.Call(c.handle, uintptr(timeout(wait)), uintptr(unsafe.Pointer(&slot)), 1)
	return slot.event, status(uint32(r))
}

func (c *Context) Transmit(id string, cmd []byte) ([]byte, error) {
	if len(cmd) == 0 || len(cmd) > 255 {
		return nil, errSize
	}
	name, err := windows.UTF16PtrFromString(id)
	if err != nil {
		return nil, err
	}
	var card uintptr
	var protocol uint32
	r, _, _ := connect.Call(c.handle, uintptr(unsafe.Pointer(name)), 2, 3, uintptr(unsafe.Pointer(&card)), uintptr(unsafe.Pointer(&protocol)))
	if err = status(uint32(r)); err != nil {
		return nil, err
	}
	defer disconnect.Call(card, 0)
	if protocol != 1 && protocol != 2 {
		return nil, errors.New("unsupported PC/SC protocol")
	}
	// SCARD_IO_REQUEST for T=0 and T=1 has no protocol-specific suffix.
	pci := [2]uint32{protocol, 8}
	buf := make([]byte, 258)
	n := uint32(len(buf))
	r, _, _ = transmit.Call(card, uintptr(unsafe.Pointer(&pci)), uintptr(unsafe.Pointer(&cmd[0])), uintptr(len(cmd)), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if err = status(uint32(r)); err != nil {
		return nil, err
	}
	if n > uint32(len(buf)) {
		return nil, errSize
	}
	return buf[:n], nil
}
