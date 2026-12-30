//go:build darwin || linux

package scard

/*
#cgo darwin LDFLAGS: -framework PCSC
#cgo linux pkg-config: libpcsclite
#include <stdlib.h>
#ifdef __APPLE__
#include <PCSC/winscard.h>
#include <PCSC/wintypes.h>
typedef SCARD_READERSTATE_A ReaderStatus;
#else
#include <winscard.h>
typedef SCARD_READERSTATE ReaderStatus;
#endif

// Use native layout (in particular, Apple's packed reader state).
static LONG observe(SCARDCONTEXT ctx, const char *name, DWORD current, DWORD ms, DWORD *state) {
 ReaderStatus slot = {0};
 slot.szReader = name;
 slot.dwCurrentState = current;
 LONG result = SCardGetStatusChange(ctx,ms,&slot,1);
 *state = slot.dwEventState;
 return result;
}

static LONG transfer(SCARDCONTEXT ctx,const char *name,unsigned char *cmd,DWORD n,unsigned char *out,DWORD *len) {
 SCARDHANDLE card;
 DWORD protocol=0;
 LONG result = SCardConnect(ctx,name,SCARD_SHARE_SHARED,SCARD_PROTOCOL_T0|SCARD_PROTOCOL_T1,&card,&protocol);
 if(result!=SCARD_S_SUCCESS) return result;
 if(protocol!=SCARD_PROTOCOL_T0 && protocol!=SCARD_PROTOCOL_T1) {
   result=SCARD_E_PROTO_MISMATCH;
 } else {
   result=SCardTransmit(card,protocol==SCARD_PROTOCOL_T0 ? SCARD_PCI_T0 : SCARD_PCI_T1,cmd,n,NULL,out,len);
 }
 SCardDisconnect(card,SCARD_LEAVE_CARD);
 return result;
}
*/
import "C"
import (
	"strings"
	"time"
	"unsafe"
)

type Context struct{ handle C.SCARDCONTEXT }

func EstablishContext() (*Context, error) {
	c := new(Context)
	return c, status(uint32(C.SCardEstablishContext(C.SCARD_SCOPE_SYSTEM, nil, nil, &c.handle)))
}

func (c *Context) Release() { C.SCardReleaseContext(c.handle) }
func (c *Context) Cancel()  { C.SCardCancel(c.handle) }

func (c *Context) ListReaders() ([]string, error) {
	var n C.DWORD
	if err := status(uint32(C.SCardListReaders(c.handle, nil, nil, &n))); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	if n > 1<<20 {
		return nil, errSize
	}
	buf := make([]byte, n)
	if err := status(uint32(C.SCardListReaders(c.handle, nil, (*C.char)(unsafe.Pointer(&buf[0])), &n))); err != nil {
		return nil, err
	}
	if n > C.DWORD(len(buf)) {
		return nil, errSize
	}
	names := strings.TrimRight(string(buf[:n]), "\x00")
	if names == "" {
		return nil, nil
	}
	return strings.Split(names, "\x00"), nil
}

func (c *Context) Status(id string, current StateFlag, wait time.Duration) (StateFlag, error) {
	name := C.CString(id)
	defer C.free(unsafe.Pointer(name))
	var flags C.DWORD
	err := status(uint32(C.observe(c.handle, name, C.DWORD(current), C.DWORD(timeout(wait)), &flags)))
	return StateFlag(flags), err
}

func (c *Context) Transmit(id string, cmd []byte) ([]byte, error) {
	if len(cmd) == 0 || len(cmd) > 255 {
		return nil, errSize
	}
	name := C.CString(id)
	defer C.free(unsafe.Pointer(name))
	buf := make([]byte, 258)
	n := C.DWORD(len(buf))
	if err := status(uint32(C.transfer(c.handle, name, (*C.uchar)(&cmd[0]), C.DWORD(len(cmd)), (*C.uchar)(&buf[0]), &n))); err != nil {
		return nil, err
	}
	if n > C.DWORD(len(buf)) {
		return nil, errSize
	}
	return buf[:n], nil
}
