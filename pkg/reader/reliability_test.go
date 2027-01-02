package reader

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spenser-d/acs-go-sdk/internal/acs"
	"github.com/spenser-d/acs-go-sdk/internal/scard"
)

// The reader stays active, but both removal and insertion notifications are lost.
func TestSilentBLESwap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
		defer cancel()
		l := &link{replies: make(chan []byte, 1)}
		start := time.Now()
		powers := 0
		l.write = func(_ context.Context, p []byte) (int, error) {
			code := byte(0x80)
			var data []byte
			switch p[7] {
			case acs.Status:
				code = 0x81
			case acs.PowerOn:
				powers++
			case acs.Transfer:
				tag := byte(1)
				if time.Since(start) > time.Second {
					tag = 2
				}
				data = []byte{tag, 2, 3, 4, 0x90, 0}
			}
			l.replies <- acs.Frame(code, p[5], p[5], data)
			return len(p), nil
		}
		var got []string
		err := l.watch(ctx, Device{}, &presence{emit: func(e Event) { got = append(got, e.State+e.UID) }})
		if !errors.Is(err, context.DeadlineExceeded) || powers != 1 || !slices.Equal(got, []string{"present01020304", "empty", "present02020304"}) {
			t.Fatal(got, powers, err)
		}
	})
}

func TestCancelDuringFinalSample(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		n := 0
		v, err := confirm(ctx, func() (string, error) {
			n++
			if n == 2 {
				cancel()
			}
			return "A", nil
		}, transientUSB)
		if v != "" || !errors.Is(err, context.Canceled) {
			t.Fatal(v, err)
		}
	})
}

type swapSlot struct{ reads int }

func (s *swapSlot) next(time.Duration) (scard.StateFlag, error) {
	if s.reads == 0 {
		return scard.StatePresent, nil
	}
	return scard.StatePresent | 1<<16, nil
}
func (s *swapSlot) read(context.Context) (string, error) {
	s.reads++
	if s.reads == 1 {
		return "A", nil
	}
	return "B", nil
}
func TestUSBChangeDuringRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var got []string
	err := watchSlot(ctx, "usb", &swapSlot{}, func(e Event) { got = append(got, e.UID); cancel() })
	if !errors.Is(err, context.Canceled) || !slices.Equal(got, []string{"B"}) {
		t.Fatal(got, err)
	}
}

func TestBLEOverflowDuringWrite(t *testing.T) {
	l := &link{replies: make(chan []byte, 1), overflow: make(chan struct{}, 1)}
	l.write = func(_ context.Context, p []byte) (int, error) {
		l.replies <- acs.Frame(0x81, p[5], 0, nil)
		l.overflow <- struct{}{}
		return len(p), nil
	}
	for range 100 {
		if r, err := l.command(t.Context(), acs.Status, nil); err == nil || r != nil {
			t.Fatal("accepted reply after overflow")
		}
		if len(l.replies) > 0 {
			<-l.replies
		}
	}
}

func TestBLEOwnership(t *testing.T) {
	ctx := t.Context()
	release, err := claimBLE(ctx, "Test-A")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("concurrent", func(t *testing.T) {
		for range 64 {
			t.Run("contender", func(t *testing.T) {
				t.Parallel()
				if _, err := ReadBLE(ctx, "test-a"); !errors.Is(err, ErrReaderBusy) {
					t.Fatal(err)
				}
				if err := WatchBLE(ctx, "TEST-A", func(Event) {}); !errors.Is(err, ErrReaderBusy) {
					t.Fatal(err)
				}
			})
		}
	})
	other, err := claimBLE(ctx, "Test-B")
	if err != nil {
		t.Fatal(err)
	}
	other()
	release()
	again, err := claimBLE(ctx, "test-a")
	if err != nil {
		t.Fatal(err)
	}
	again()
}

func TestCanceledOperations(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadUSBContext(ctx, "ACS ACR122U"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := ReadBLE(ctx, "test"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := ScanBLE(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if WatchUSB(t.Context(), "ACS ACR122U", nil) == nil || WatchBLE(t.Context(), "test", nil) == nil {
		t.Fatal("missing callback accepted")
	}
}

func TestUIDLengths(t *testing.T) {
	for n := 0; n <= 256; n++ {
		data := append(make([]byte, n), 0x90, 0)
		value, err := uid(data)
		valid := n == 4 || n == 7 || n == 8 || n == 10
		if (err == nil) != valid || (value != "") != valid {
			t.Fatalf("length %d: %v", n, err)
		}
	}
}

func TestBLEFlapping(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		var times []int64
		connect := func(ctx context.Context, id string, run func(*link, Device) error) error {
			times = append(times, time.Since(start).Milliseconds())
			if len(times) == 6 {
				cancel()
				return ctx.Err()
			}
			return run(&link{write: func(context.Context, []byte) (int, error) {
				return 0, errors.New("write failed")
			}}, Device{})
		}
		err := reconnect(ctx, "test", func(Event) {}, connect)
		if !errors.Is(err, context.Canceled) || !slices.Equal(times, []int64{0, 250, 750, 1750, 3750, 5750}) {
			t.Fatal(times, err)
		}
	})
}

func TestUSBSlotIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		_, err := withSlot(ctx, "A", func() (string, error) {
			deadline, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			if _, err := withSlot(deadline, "B", func() (string, error) { return "ok", nil }); err != nil {
				t.Fatal(err)
			}
			_, err := withSlot(deadline, "A", func() (string, error) { t.Fatal("overlapping reads"); return "", nil })
			return "", err
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if _, err := withSlot(ctx, "A", func() (string, error) { return "ok", nil }); err != nil {
			t.Fatal(err)
		}
		usbAccess.Lock()
		defer usbAccess.Unlock()
		if len(usbAccess.gates) != 0 {
			t.Fatal("slot gate leaked")
		}
	})
}

func TestWaitUSB(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		attempts := []error{errUSB6300, ErrNoCard, ErrUnstable, scard.ErrResetCard, nil}
		v, err := waitUSB(ctx, func() (string, error) {
			e := attempts[0]
			attempts = attempts[1:]
			if e != nil {
				return "", e
			}
			return "B", nil
		})
		if err != nil || v != "B" {
			t.Fatal(v, err)
		}
		fatal := errors.New("unavailable")
		if _, err := waitUSB(ctx, func() (string, error) { return "", fatal }); err != fatal {
			t.Fatal(err)
		}
		if _, err := waitUSB(ctx, func() (string, error) { return "", ErrNoCard }); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
}

func TestUSBRemovalDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := &replaySlot{start: time.Now(), cancel: cancel, events: []observation{
			{MS: 0, State: "present", Tag: 1},
			{MS: 350, State: "empty"}, {MS: 953, State: "present", Tag: 1},
			{MS: 1500, State: "empty"}, {MS: 1700, State: "present", Tag: 2},
			{MS: 2000, State: "empty"}, {MS: 3300, State: "present", Tag: 2},
		}}
		var got []string
		err := watchSlotDelay(ctx, "usb", s, func(e Event) { got = append(got, e.State+e.UID) }, time.Second)
		if !errors.Is(err, context.Canceled) || !slices.Equal(got, []string{"present1", "empty", "present2", "empty", "present2"}) {
			t.Fatal(got, err)
		}
	})
}
