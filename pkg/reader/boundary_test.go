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

// A replacement reader can inherit the same slot name before the next poll.
type unplugDuringRead struct {
	statusCalls  int
	unplugOnRead bool
	cardError    bool
}

func (s *unplugDuringRead) next(time.Duration) (scard.StateFlag, error) {
	s.statusCalls++
	switch s.statusCalls {
	case 1:
		return scard.StatePresent, nil
	case 2:
		if s.unplugOnRead {
			return scard.StatePresent | 1<<16, nil
		}
		return scard.StateUnknown, nil
	default:
		return 0, errors.New("continued monitoring a reassigned slot")
	}
}

func (s *unplugDuringRead) read(context.Context) (string, error) {
	if s.unplugOnRead {
		return "", usbError(scard.ErrReaderUnavailable)
	}
	if s.cardError {
		return "", APDUError(0x6a81)
	}
	return "01020304", nil
}

func TestWatchUSBStopsOnUnplugDuringConfirmation(t *testing.T) {
	for _, unplugOnRead := range []bool{false, true} {
		var states []string
		s := &unplugDuringRead{unplugOnRead: unplugOnRead}
		err := watchSlot(t.Context(), "slot", s, func(e Event) {
			states = append(states, e.State)
		})
		if !errors.Is(err, ErrUnavailable) || !slices.Equal(states, []string{StateUnavailable}) {
			t.Errorf("unplug during transmit %t: states %v, error %v", unplugOnRead, states, err)
		}
	}
}

type changingInventory struct{ simulatedPCSC }

func (changingInventory) ListReaders() ([]string, error) {
	return []string{"ACS ACR122U 1", "ACS ACR122U 2"}, nil
}

func (changingInventory) Status(id string, _ scard.StateFlag, _ time.Duration) (scard.StateFlag, error) {
	if id == "ACS ACR122U 1" {
		return 0, scard.ErrUnknownReader
	}
	return scard.StatePresent, nil
}

func TestListKeepsRemainingSlotAfterHotplug(t *testing.T) {
	ds, err := listSlots(t.Context(), &changingInventory{})
	if err != nil || len(ds) != 1 || ds[0].ID != "ACS ACR122U 2" {
		t.Fatal(ds, err)
	}
}

func TestUSBOneShotRejectsUnpluggedSlot(t *testing.T) {
	for _, cardError := range []bool{false, true} {
		v, err := readSlot(t.Context(), &unplugDuringRead{cardError: cardError})
		if v != "" || !errors.Is(err, ErrUnavailable) {
			t.Fatal(v, err)
		}
	}
}

func TestWaitUSBContinuesPastUnreadableCard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		v, err := waitUSB(t.Context(), func() (string, error) {
			calls++
			if calls == 1 {
				return "", APDUError(0x6a81)
			}
			return "01020304", nil
		})
		if err != nil || v != "01020304" {
			t.Fatal(v, err)
		}
	})
}

func TestBLERejectsUnsolicitedReplies(t *testing.T) {
	for _, extra := range []bool{false, true} {
		l := newLink()
		writes := 0
		reply := acs.Frame(0x81, 0, 0, nil)
		if !extra {
			l.receive(2, reply)
		}
		l.write = func(_ context.Context, data []byte) (int, error) {
			writes++
			if extra {
				l.receive(2, reply)
				l.receive(2, reply)
			}
			return len(data), nil
		}
		r, err := l.command(t.Context(), acs.Status, nil)
		if err == nil || r != nil || !extra && writes != 0 {
			t.Errorf("extra %t: writes %d, reply %v, error %v", extra, writes, r, err)
		}
	}
}

// Reference values from the ACR1555 plain-mode reader profile. Checking
// against the profile also catches errors shared by discovery and its mocks.
func TestGATTIdentifiers(t *testing.T) {
	for index, want := range []string{
		"00003970-817c-48df-8db2-476a8134ede0",
		"00003971-817c-48df-8db2-476a8134ede0",
		"00003972-817c-48df-8db2-476a8134ede0",
		"00003973-817c-48df-8db2-476a8134ede0",
	} {
		if got := service(index); got != want {
			t.Fatalf("UUID %d: %s", index, got)
		}
	}
}

func TestPermanentBLEFailureStopsWatch(t *testing.T) {
	for _, cause := range []error{ErrUnsupported, ErrPermission, ErrWriteSize} {
		err := reconnect(t.Context(), "radio", func(e Event) {
			t.Fatal("retried permanent failure", e)
		}, func(context.Context, string, func(*link, Device) error) error { return cause })
		if !errors.Is(err, cause) {
			t.Fatal(err)
		}
	}
}

func TestBLECoalescedInsertionDuringStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := true
		var l *link
		l = scripted(t, func(cmd byte) answer {
			if first {
				first = false
				l.receive(3, []byte{0x50, 2})
				l.receive(3, []byte{0x50, 3})
				return answer{status: 2}
			}
			if cmd == acs.Transfer {
				return answer{data: []byte{1, 2, 3, 4, 0x90, 0}}
			}
			return answer{}
		})
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		if v, err := l.readOnce(ctx, startupGrace); err != nil || v != "01020304" {
			t.Fatal(v, err)
		}
	})
}

func TestBLERejectsSmallWriteCapacityBeforeReady(t *testing.T) {
	scan := func(ctx context.Context, visit func(Device)) error {
		visit(Device{ID: "A", Name: "ACR1555"})
		return ctx.Err()
	}
	connect := func(ctx context.Context, d Device, l *link, run func() error) error {
		l.capacity = payloadSize(23)
		l.write = func(context.Context, []byte) (int, error) {
			t.Fatal("wrote to an unusable reader")
			return 0, nil
		}
		return run()
	}
	err := openWith(t.Context(), "A", scan, connect, func(*link, Device) error {
		t.Fatal("announced a connection without enough space for GET UID")
		return nil
	})
	if !errors.Is(err, ErrWriteSize) {
		t.Fatal(err)
	}
}

func TestBackoffResetsCeilingAfterRediscovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var online time.Time
		attempt := 0
		connect := func(ctx context.Context, _ string, _ func(*link, Device) error) error {
			attempt++
			if attempt <= 7 {
				return ErrUnavailable
			}
			if attempt == 8 {
				online = time.Now()
				return errors.New("bad frame")
			}
			cancel()
			return ctx.Err()
		}
		err := reconnect(ctx, "ble", func(Event) {}, connect)
		if !errors.Is(err, context.Canceled) || time.Since(online) != 2*time.Second {
			t.Fatal(time.Since(online), err)
		}
	})
}

func TestReconnectReportsContinuingCardFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var faults int
		var active *link
		connect := func(ctx context.Context, _ string, run func(*link, Device) error) error {
			active = scripted(t, func(cmd byte) answer {
				if cmd == acs.Transfer {
					return answer{data: []byte{0x6a, 0x81}}
				}
				return answer{}
			})
			return run(active, Device{})
		}
		err := reconnect(ctx, "reader", func(e Event) {
			if e.State == StateReadError {
				faults++
				if faults == 1 {
					active.disconnected()
				} else {
					cancel()
				}
			}
		}, connect)
		if !errors.Is(err, context.Canceled) || faults != 2 {
			t.Fatal(err, faults)
		}
	})
}

func TestSessionDeadlineDuringCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		s, err := openSession(ctx, "deadline", func(ctx context.Context, id string, run func(*link, Device) error) error {
			l := newLink()
			l.write = func(ctx context.Context, _ []byte) (int, error) {
				<-ctx.Done()
				return 0, ctx.Err()
			}
			return run(l, Device{})
		})
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := s.Read(t.Context())
		if closeErr := s.Close(); !errors.Is(readErr, context.DeadlineExceeded) || !errors.Is(closeErr, context.DeadlineExceeded) {
			t.Fatal(readErr, closeErr)
		}
	})
}

func TestCanceledReadDoesNotWaitForBlockedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := openSession(t.Context(), "blocked", func(ctx context.Context, id string, run func(*link, Device) error) error {
			l := newLink()
			l.write = func(ctx context.Context, _ []byte) (int, error) {
				time.Sleep(time.Second)
				return 0, ctx.Err()
			}
			return run(l, Device{})
		})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, readErr := s.Read(ctx)
		if !errors.Is(readErr, context.DeadlineExceeded) || time.Since(start) != 50*time.Millisecond {
			t.Error(time.Since(start), readErr)
		}
		if release, err := claimBLE(t.Context(), "blocked"); !errors.Is(err, ErrReaderBusy) {
			if release != nil {
				release()
			}
			t.Error("released a busy reader", err)
		}
		<-s.done
		if err := s.Close(); !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
	})
}
