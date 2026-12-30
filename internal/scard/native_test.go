package scard

import (
	"errors"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"
)

// This opt-in test needs a running PC/SC service. It never connects to a
// card. Repeated same-name calls exercise the lifetime of the native buffers.
func TestNativeStatus(t *testing.T) {
	if os.Getenv("ACS_TEST_PCSC") != "1" {
		t.Skip("set ACS_TEST_PCSC=1 to exercise the local PC/SC service")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			c, err := EstablishContext()
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Release()
			names, err := c.ListReaders()
			if err != nil && !errors.Is(err, ErrNoReadersAvailable) {
				t.Error(err)
				return
			}
			name := "ACS Go SDK missing test slot"
			missing := len(names) == 0
			if !missing {
				name = names[0]
			}
			for range 25 {
				runtime.GC()
				flags, err := c.Status(name, StateUnaware, 20*time.Millisecond)
				if missing && (errors.Is(err, ErrUnknownReader) || errors.Is(err, ErrReaderUnavailable) || errors.Is(err, ErrNoReadersAvailable) || flags&StateUnknown != 0) {
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				if flags&(StateUnknown|StateUnavailable) != 0 {
					t.Error("slot became unavailable")
					return
				}
			}
		})
	}
	wg.Wait()
}
