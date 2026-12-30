// Package scard implements the small read-only PC/SC surface used by the SDK.
// A context belongs to one operation. Only Cancel may run concurrently.
package scard

import (
	"errors"
	"fmt"
	"time"
)

type Error uint32

func (e Error) Error() string { return fmt.Sprintf("PC/SC error 0x%08X", uint32(e)) }
func status(n uint32) error {
	if n == 0 {
		return nil
	}
	return Error(n)
}

const (
	ErrUnknownReader      Error = 0x80100009
	ErrTimeout            Error = 0x8010000a
	ErrSharingViolation   Error = 0x8010000b
	ErrNoSmartcard        Error = 0x8010000c
	ErrNotReady           Error = 0x80100010
	ErrReaderUnavailable  Error = 0x80100017
	ErrNoService          Error = 0x8010001d
	ErrServiceStopped     Error = 0x8010001e
	ErrNoReadersAvailable Error = 0x8010002e
	ErrUnresponsiveCard   Error = 0x80100066
	ErrUnpoweredCard      Error = 0x80100067
	ErrResetCard          Error = 0x80100068
	ErrRemovedCard        Error = 0x80100069
)

type StateFlag uint32

const (
	StateUnaware     StateFlag = 0
	StateChanged     StateFlag = 2
	StateUnknown     StateFlag = 4
	StateUnavailable StateFlag = 8
	StateEmpty       StateFlag = 16
	StatePresent     StateFlag = 32
	StateMute        StateFlag = 512
)

var errSize = errors.New("invalid PC/SC buffer size")

func timeout(wait time.Duration) uint32 {
	if wait <= 0 {
		return 0
	}
	return uint32(min(1+(wait-1)/time.Millisecond, 0xfffffffe))
}
