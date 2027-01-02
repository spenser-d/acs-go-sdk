package reader

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework CoreBluetooth
#include <stdint.h>
#include <stdlib.h>
void *acsStart(uintptr_t, const char *);
void acsStop(void *);
int acsWrite(void *, const void *, int);
*/
import "C"
import (
	"context"
	"errors"
	"fmt"
	"runtime/cgo"
	"time"
	"unsafe"

	"github.com/spenser-d/acs-go-sdk/internal/acs"
)

type appleRadio struct {
	visit func(Device)
	l     *link
	ready chan int
	fail  chan error
}

//export acsEvent
func acsEvent(handle C.uintptr_t, kind C.int, id, name *C.char, data unsafe.Pointer, n C.int) {
	r := cgo.Handle(handle).Value().(*appleRadio)
	switch kind {
	case 0:
		r.visit(Device{ID: C.GoString(id), Name: C.GoString(name), RSSI: int16(n)})
	case 1:
		select {
		case r.ready <- int(n):
		default:
		}
	case 2, 3:
		if n <= 0 || n > acs.MaxFrame || data == nil {
			r.l.disconnected()
			return
		}
		r.l.receive(int(kind), C.GoBytes(data, n))
	default:
		cause := ErrBluetooth
		if kind == 4 {
			cause = ErrPermission
		}
		if kind == 5 {
			cause = ErrUnavailable
		}
		if kind == 7 {
			cause = ErrUnsupported
		}
		select {
		case r.fail <- fmt.Errorf("%w: %s", cause, C.GoString(name)):
		default:
		}
		if r.l != nil {
			r.l.disconnected()
		}
	}
}

func nativeScan(ctx context.Context, visit func(Device)) error {
	return appleRun(ctx, "", &appleRadio{visit: visit}, nil)
}

func nativeConnect(ctx context.Context, d Device, l *link, run func() error) error {
	return appleRun(ctx, d.ID, &appleRadio{l: l}, run)
}

func appleRun(ctx context.Context, id string, r *appleRadio, run func() error) error {
	r.ready = make(chan int, 1)
	r.fail = make(chan error, 1)
	handle := cgo.NewHandle(r)
	defer handle.Delete()
	key := C.CString(id)
	defer C.free(unsafe.Pointer(key))
	radio := C.acsStart(C.uintptr_t(handle), key)
	if radio == nil {
		return ErrBluetooth
	}
	defer C.acsStop(radio)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case e := <-r.fail:
		return e
	case capacity := <-r.ready:
		if capacity <= 0 {
			return ErrWriteSize
		}
		r.l.capacity = capacity
		r.l.write = func(ctx context.Context, p []byte) (int, error) {
			for {
				if err := ctx.Err(); err != nil {
					return 0, err
				}
				switch C.acsWrite(radio, unsafe.Pointer(&p[0]), C.int(len(p))) {
				case 1:
					return len(p), nil
				case -1:
					return 0, ErrUnavailable
				}
				select {
				case <-ctx.Done():
					return 0, ctx.Err()
				case <-r.l.lost:
					return 0, ErrUnavailable
				case <-time.After(10 * time.Millisecond):
				}
			}
		}
		err := run()
		if errors.Is(err, ErrUnavailable) {
			// A disconnect signal can also indicate a revoked permission,
			// lost service, or powered-off adapter. Keep the native cause.
			select {
			case cause := <-r.fail:
				return cause
			default:
			}
		}
		return err
	}
}
