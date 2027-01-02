package reader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spenser-d/acs-go-sdk/internal/acs"
	"github.com/spenser-d/acs-go-sdk/internal/scard"
)

func TestUIDConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			in   []string
			want string
		}{
			{[]string{"", "A", "A"}, "A"},
			{[]string{"A", "B", "B"}, "B"},
			{[]string{"A", "B", "A", "B"}, ""},
			{[]string{"A", "", "A", ""}, ""},
			{[]string{"", "", "", ""}, ""},
		} {
			i := 0
			value, err := confirm(t.Context(), func() (string, error) {
				s := tc.in[i]
				i++
				if s == "" {
					return "", scard.ErrNoSmartcard
				}
				return s, nil
			}, transientUSB)
			if i != len(tc.in) || value != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("%v: %d reads, %q, %v", tc.in, i, value, err)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		_, err := confirm(ctx, func() (string, error) { calls++; cancel(); return "A", nil }, transientUSB)
		if !errors.Is(err, context.Canceled) || calls != 1 {
			t.Fatal(calls, err)
		}
	})
}

// The saved log contains observed events, not raw PC/SC samples. Model each
// recorded state as held until the next transition and use a virtual clock.
type observation struct {
	MS                   int
	Reader, State, Error string
	Tag                  int
}
type replaySlot struct {
	start  time.Time
	events []observation
	cancel context.CancelFunc
}

func (s *replaySlot) now() int { return int(time.Since(s.start).Milliseconds()) }
func (s *replaySlot) at() observation {
	var state observation
	for _, v := range s.events {
		if v.MS > s.now() {
			break
		}
		state = v
	}
	return state
}
func (s *replaySlot) next(wait time.Duration) (scard.StateFlag, error) {
	for _, v := range s.events {
		if v.MS > s.now() {
			wait = min(wait, time.Duration(v.MS-s.now())*time.Millisecond)
			break
		}
	}
	time.Sleep(wait)
	if s.now() > s.events[len(s.events)-1].MS+1500 {
		s.cancel()
	}
	switch s.at().State {
	case "present":
		return scard.StatePresent, nil
	case "unresponsive":
		return scard.StateMute, nil
	default:
		return scard.StateEmpty, nil
	}
}
func (s *replaySlot) read(ctx context.Context) (string, error) {
	return confirm(ctx, func() (string, error) {
		v := s.at()
		if v.Error != "" || v.Tag == 0 {
			return "", scard.ErrNoSmartcard
		}
		return fmt.Sprint(v.Tag), nil
	}, transientUSB)
}
func TestReplayUSB(t *testing.T) {
	f, err := os.Open("testdata/usb-events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	records := map[string][]observation{}
	dec := json.NewDecoder(f)
	for dec.More() {
		var r observation
		if err := dec.Decode(&r); err != nil {
			t.Fatal(err)
		}
		records[r.Reader] = append(records[r.Reader], r)
	}
	for id, want := range map[string]string{"USB-A": "22224511", "USB-B": "1111222"} {
		t.Run(id, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var got string
				last := ""
				s := &replaySlot{start: time.Now(), events: records[id], cancel: cancel}
				err := watchSlot(ctx, id, s, func(e Event) {
					if e.Error != "" || e.State == last {
						t.Fatal(e)
					}
					last = e.State
					got += e.UID
				})
				if !errors.Is(err, context.Canceled) || got != want {
					t.Fatal(got, err)
				}
			})
		})
	}
}

func TestUSBRecoveryWithoutStateChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := &replaySlot{start: time.Now(), cancel: cancel, events: []observation{
			{MS: 0, State: "present", Error: "not ready"},
			{MS: 1500, State: "present", Tag: 1},
			{MS: 3000, State: "empty"}, {MS: 3010, State: "present", Tag: 1},
			{MS: 3400, State: "empty"}, {MS: 3600, State: "present", Tag: 1},
		}}
		var got []string
		if err := watchSlot(ctx, "usb", s, func(e Event) { got = append(got, e.State+e.UID) }); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if !slices.Equal(got, []string{"read_error", "present1", "empty", "present1"}) {
			t.Fatal(got)
		}
	})
}

func TestReplacementWithoutEmpty(t *testing.T) {
	var got []string
	p := presence{emit: func(e Event) { got = append(got, e.State+e.UID) }}
	for _, v := range []string{"A", "A", "B", "B"} {
		p.report(Device{}, v, nil)
	}
	if !slices.Equal(got, []string{"presentA", "empty", "presentB"}) {
		t.Fatal(got)
	}
}

func TestBLERecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var got []string
		sessions := 0
		connect := func(ctx context.Context, id string, run func(*link, Device) error) error {
			sessions++
			if sessions == 1 {
				return errors.New("adapter unavailable")
			}
			if sessions > 3 {
				t.Fatal("retry loop")
			}
			l := &link{replies: make(chan []byte, 1)}
			alive := true
			l.connected = func() (bool, error) { return alive, nil }
			l.write = func(_ context.Context, p []byte) (int, error) {
				if !alive {
					t.Fatal("write attempted after disconnect")
				}
				var data []byte
				code := byte(0x80)
				if p[7] == acs.Status {
					code = 0x81
				}
				if p[7] == acs.Transfer {
					data = []byte{1, 2, 3, 4, 0x90, 0}
				}
				l.replies <- acs.Frame(code, p[5], p[5], data)
				if p[5] == 3 {
					alive = false
				}
				return len(p), nil
			}
			return run(l, Device{ID: id})
		}
		err := reconnect(ctx, "test", func(e Event) {
			got = append(got, e.State)
			if e.State == "recovered" {
				cancel()
			}
		}, connect)
		if !errors.Is(err, context.Canceled) || !slices.Equal(got, []string{"retrying", "connected", "present", "retrying", "connected", "recovered"}) {
			t.Fatal(got, err)
		}
	})
}

// No empty state and no counter change. Reconcile a swap from a held UID.
func TestCoalescedUSBChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		slot := &replaySlot{start: time.Now(), cancel: cancel, events: []observation{
			{MS: 0, State: "present", Tag: 1}, {MS: 1000, State: "present", Tag: 2},
		}}
		var events []string
		if err := watchSlot(ctx, "USB", slot, func(e Event) { events = append(events, e.State+e.UID) }); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if !slices.Equal(events, []string{"present1", "empty", "present2"}) {
			t.Fatal(events)
		}
	})
}

func TestBLEBurstAndSequenceWrap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		l := &link{seq: 254, events: make(chan byte, 3), replies: make(chan []byte, 1)}
		l.events <- 3
		l.events <- 2
		l.events <- 3
		count := 0
		l.write = func(_ context.Context, p []byte) (int, error) {
			count++
			if p[5] != byte(253+count) {
				t.Fatalf("sequence skipped on command %d", count)
			}
			code := byte(0x80)
			var data []byte
			if p[7] == acs.Status {
				code = 0x81
			}
			if p[7] == acs.Transfer {
				data = []byte{1, 2, 3, 4, 0x90, 0}
			}
			l.replies <- acs.Frame(code, p[5], p[5], data)
			return len(p), nil
		}
		var got []string
		err := l.watch(ctx, Device{}, &presence{emit: func(e Event) { got = append(got, e.State+e.UID) }})
		if !errors.Is(err, context.DeadlineExceeded) || count < 7 || !slices.Equal(got, []string{"present01020304"}) {
			t.Fatal(got, count, err)
		}
	})
}

func TestBLEFailureBoundaries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		writes := 0
		l := &link{overflow: make(chan struct{}, 1), write: func(_ context.Context, p []byte) (int, error) { writes++; return len(p), nil }}
		l.overflow <- struct{}{}
		if _, err := l.command(t.Context(), acs.Status, nil); err == nil || writes != 0 {
			t.Fatal("ignored overflow")
		}
		start := time.Now()
		if _, err := l.command(t.Context(), acs.Status, nil); err == nil || writes != 1 || time.Since(start) != 3*time.Second {
			t.Fatal("missing deadline")
		}
	})
}
