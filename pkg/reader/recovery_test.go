package reader

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spenser-d/acs-go-sdk/internal/acs"
	"github.com/spenser-d/acs-go-sdk/internal/scard"
)

// Simulate complete frames, including the CCID failure fields and checksum.
// A new session cannot obscure a sequence error in the original session.
type answer struct {
	status, code byte
	data         []byte
}

func scripted(t *testing.T, respond func(byte) answer) *link {
	l := newLink()
	var seq byte
	l.write = func(ctx context.Context, p []byte) (int, error) {
		if p[5] != seq || seq != 0 && p[6] != seq-1 {
			t.Fatal("lost sequence", p[5], p[6], seq)
		}
		x := respond(p[7])
		typ := byte(0x80)
		if p[7] == acs.Status {
			typ = 0x81
		}
		r := acs.Frame(typ, seq, seq, x.data)
		seq++
		r[14], r[15] = x.status, x.code
		r[len(r)-2] ^= x.status ^ x.code
		l.receive(2, r)
		return len(p), nil
	}
	return l
}

func TestWatchSurvivesCardErrors(t *testing.T) {
	for name, fault := range map[string]answer{
		"absent":      {status: 0x42, code: 0xfe},
		"inactive":    {status: 0x41, code: 0xfe},
		"powerLost":   {status: 2},
		"temporary":   {data: []byte{0x63, 0}},
		"unsupported": {data: []byte{0x6a, 0x81}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				bad := true
				n := 0
				l := scripted(t, func(cmd byte) answer {
					if cmd == acs.Status && n > 0 && bad && fault.status&3 == 2 {
						return answer{status: 2}
					}
					if cmd == acs.PowerOn && name == "powerLost" && bad {
						n++
						return fault
					}
					if cmd == acs.Transfer {
						if bad {
							n++
							return fault
						}
						return answer{data: []byte{1, 2, 3, 4, 0x90, 0}}
					}
					return answer{}
				})
				var got []string
				err := l.watch(ctx, Device{}, &presence{emit: func(e Event) {
					got = append(got, e.State+e.UID)
					bad = false
					if e.State == StatePresent {
						cancel()
					}
				}})
				want := StateReadError
				if fault.status&3 == 2 {
					want = StateEmpty
				}
				if !errors.Is(err, context.Canceled) || !slices.Equal(got, []string{want, "present01020304"}) {
					t.Fatal(got, err)
				}
				if n > attempts {
					t.Fatal("unbounded retries", n)
				}
			})
		})
	}
}

func TestReactivateSilentReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		powers, reads := 0, 0
		l := scripted(t, func(c byte) answer {
			if c == acs.PowerOn {
				powers++
			}
			if c == acs.Transfer {
				reads++
				if powers == 1 && reads > 2 {
					return answer{status: 0x41, code: 0xfe}
				}
				return answer{data: []byte{byte(powers), 0, 0, 1, 0x90, 0}}
			}
			return answer{}
		})
		var got []string
		err := l.watch(ctx, Device{}, &presence{emit: func(e Event) {
			got = append(got, e.State+e.UID)
			if len(got) == 3 {
				cancel()
			}
		}})
		if !errors.Is(err, context.Canceled) || powers != 2 || !slices.Equal(got, []string{"present01000001", "empty", "present02000001"}) {
			t.Fatal(err, powers, got)
		}
	})
}

func TestLimitsAndDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLink()
		l.capacity = payloadSize(23)
		l.write = func(ctx context.Context, p []byte) (int, error) { <-ctx.Done(); return 0, ctx.Err() }
		if _, err := l.command(t.Context(), acs.Transfer, getUID()); !errors.Is(err, ErrWriteSize) {
			t.Fatal(err)
		}
		l.capacity = payloadSize(27)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := l.command(ctx, acs.Transfer, getUID())
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 100*time.Millisecond {
			t.Fatal(err)
		}
	})
}

func TestStaleHintsAndIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := 0
		l := scripted(t, func(c byte) answer { n++; return answer{status: 2} })
		for range 1000 {
			l.receive(3, []byte{0x50, 3})
		}
		start := time.Now()
		if _, err := l.readOnce(t.Context(), 1500*time.Millisecond); !errors.Is(err, ErrNoCard) || time.Since(start) != 1500*time.Millisecond {
			t.Fatal(err)
		}
		if n != 3 {
			t.Fatal(n)
		}
		n = 0
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		_ = l.watch(ctx, Device{}, &presence{emit: func(Event) {}})
		if n != 4 {
			t.Fatal(n)
		}
	})
}

func TestDiscoveryLifecycle(t *testing.T) {
	// Session setup is bounded even when the adapter never signals readiness.
	ctx, cancel := context.WithCancel(t.Context())
	scan := func(ctx context.Context, visit func(Device)) error {
		visit(Device{ID: "x", Name: "other"})
		visit(Device{ID: "A", Name: "ACR1555"})
		<-ctx.Done()
		return ctx.Err()
	}
	err := openWith(ctx, "a", scan, func(setup context.Context, _ Device, _ *link, _ func() error) error {
		cancel()
		<-setup.Done()
		return setup.Err()
	}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	matches, err := discover(t.Context(), "A", scan)
	if err != nil || len(matches) != 1 || matches[0].Transport != TransportBLE {
		t.Fatal(matches, err)
	}
	release, err := claimBLE(t.Context(), "A")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err = claimBLE(t.Context(), " a "); !errors.Is(err, ErrReaderBusy) {
		t.Fatal(err)
	}
}

type simulatedPCSC struct {
	canceled chan struct{}
	released bool
}

func (c *simulatedPCSC) Cancel()  { close(c.canceled) }
func (c *simulatedPCSC) Release() { c.released = true }
func (c *simulatedPCSC) ListReaders() ([]string, error) {
	return []string{"ACS ACR1555 ICC", "ACS ACR1555 SAM", "Advanced Card Systems, Ltd ACR122U PICC"}, nil
}

func (c *simulatedPCSC) Status(_ string, state scard.StateFlag, _ time.Duration) (scard.StateFlag, error) {
	if state != 0 {
		return 0, scard.ErrTimeout
	}
	return scard.StatePresent, nil
}

func (c *simulatedPCSC) Transmit(_ string, _ []byte) ([]byte, error) {
	return []byte{1, 2, 3, 4, 0x90, 0}, nil
}

func TestUSBDriverBoundary(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &simulatedPCSC{canceled: make(chan struct{})}
	stop := releaseOnCancel(ctx, c)
	ds, err := listSlots(ctx, c)
	if err != nil || len(ds) != 1 || ds[0].State != "present" || ds[0].ID != "Advanced Card Systems, Ltd ACR122U PICC" {
		t.Fatal(ds, err)
	}
	s := pcscSlot{ctx: c, id: ds[0].ID, current: scard.StatePresent}
	if flags, err := s.next(time.Millisecond); err != nil || flags != scard.StatePresent {
		t.Fatal(flags, err)
	}
	if v, err := s.read(ctx); err != nil || v != "01020304" {
		t.Fatal(v, err)
	}
	cancel()
	select {
	case <-c.canceled:
	case <-time.After(time.Second):
		t.Fatal("native cancel missing")
	}
	stop()
	if !c.released {
		t.Fatal("context leaked")
	}
	for _, err := range []error{scard.ErrRemovedCard, scard.ErrUnpoweredCard, errUSB6300} {
		if !transientUSB(fmt.Errorf("driver: %w", err)) {
			t.Fatal(err)
		}
	}
}

type dropout struct {
	start time.Time
	n     int
}

func (s *dropout) next(wait time.Duration) (scard.StateFlag, error) {
	time.Sleep(wait)
	elapsed := time.Since(s.start)
	if elapsed >= 2200*time.Millisecond && elapsed < 2600*time.Millisecond {
		return scard.StateEmpty, nil
	}
	return scard.StatePresent, nil
}

func (s *dropout) read(context.Context) (string, error) {
	s.n++
	if s.n == 2 {
		return "", errUSB6300
	}
	return "A", nil
}

func TestRemovalDelayFilters6300(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		var got []string
		_ = watchSlotDelay(ctx, "usb", &dropout{start: time.Now()}, func(e Event) { got = append(got, e.State) }, time.Second)
		if !slices.Equal(got, []string{StatePresent}) {
			t.Fatal(got)
		}
	})
}

func TestPersistentSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		closed := make(chan struct{})
		powers := 0
		connect := func(ctx context.Context, id string, run func(*link, Device) error) error {
			defer close(closed)
			l := scripted(t, func(c byte) answer {
				if c == acs.PowerOn {
					powers++
				}
				if c == acs.Transfer {
					return answer{data: []byte{1, 2, 3, 4, 0x90, 0}}
				}
				return answer{}
			})
			return run(l, Device{})
		}
		s, err := openSession(t.Context(), "shared", connect)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := OpenBLE(t.Context(), " Shared "); !errors.Is(err, ErrReaderBusy) {
			t.Fatal(err)
		}
		for range 100 {
			uid, err := s.Read(t.Context())
			if err != nil || uid != "01020304" {
				t.Fatal(uid, err)
			}
		}
		for range 2 {
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-closed:
			if powers != 1 {
				t.Fatal("power cycles", powers)
			}
		default:
			t.Fatal("connection not closed")
		}
		if _, err := s.Read(t.Context()); err == nil {
			t.Fatal("read after close")
		}
	})
}

func TestCloseDuringSessionRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		s, err := openSession(t.Context(), "radio", func(ctx context.Context, id string, run func(*link, Device) error) error {
			l := newLink()
			l.write = func(ctx context.Context, p []byte) (int, error) { close(started); <-ctx.Done(); return 0, ctx.Err() }
			return run(l, Device{})
		})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := s.Read(t.Context()); done <- err }()
		<-started
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func TestSetupDeadlineAndRollback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scan := func(ctx context.Context, visit func(Device)) error {
			visit(Device{ID: "A", Name: "ACR1555"})
			return ctx.Err()
		}
		cleaned := false
		start := time.Now()
		err := openWith(t.Context(), "A", scan, func(ctx context.Context, _ Device, _ *link, _ func() error) error {
			defer func() { cleaned = true }()
			<-ctx.Done()
			return ctx.Err()
		}, nil)
		if !cleaned || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 15*time.Second {
			t.Fatal(cleaned, err)
		}
	})
}

func TestCorruptionStillEndsSession(t *testing.T) {
	l := newLink()
	l.write = func(ctx context.Context, p []byte) (int, error) {
		reply := acs.Frame(0x81, p[5], 0, nil)
		reply[17] ^= 1
		l.receive(2, reply)
		return len(p), nil
	}
	err := l.watch(t.Context(), Device{}, &presence{emit: func(Event) { t.Fatal("event for corrupt frame") }})
	if err == nil || cardFailure(err) {
		t.Fatal(err)
	}
}
