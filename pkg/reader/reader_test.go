package reader

import (
	"context"
	"encoding/hex"
	"errors"
	"github.com/spenser-d/acs-go-sdk/internal/acs"
	"github.com/spenser-d/acs-go-sdk/internal/scard"
	"testing"
	"time"
)

func TestUID(t *testing.T) {
	for _, p := range [][]byte{nil, {0x90}, {0x90, 0}, {1, 0x6a, 0x81}} {
		if _, err := uid(p); err == nil {
			t.Fatalf("accepted %x", p)
		}
	}
	if got, err := uid([]byte{0, 0x12, 0xab, 0xff, 0x90, 0}); err != nil || got != "0012ABFF" {
		t.Fatal(got, err)
	}
}
func TestUSB(t *testing.T) {
	if state(scard.StatePresent|scard.StateMute) != "unresponsive" || state(scard.StatePresent) != "present" || state(scard.StateEmpty) != "empty" {
		t.Fatal("bad state")
	}
	if !supported("ACS ACR122U PICC Interface 01") || supported("ACS ACR1555 SAM") || supported("other") {
		t.Fatal("bad slot filter")
	}
}
func TestBLERead(t *testing.T) {
	l := &link{replies: make(chan []byte, 2)}
	// Captured empty and active status shapes, synthetic ATR and UID.
	l.write = func(_ context.Context, p []byte) (int, error) {
		var data []byte
		code := byte(0x80)
		switch p[7] {
		case acs.Status:
			code = 0x81
		case acs.PowerOn:
			data = []byte{0x3b, 0}
		case acs.Transfer:
			if hex.EncodeToString(p[17:len(p)-2]) != "ffca000000" || p[6] != p[5]-1 {
				t.Fatal("bad request")
			}
			data = []byte{0, 0xaa, 0x55, 1, 0x90, 0}
		default:
			t.Fatal("unexpected command")
		}
		b := acs.Frame(code, p[5], p[5], data)
		l.replies <- b[:5]
		l.replies <- b[5:]
		return len(p), nil
	}
	if _, err := l.command(context.Background(), acs.Status, nil); err != nil {
		t.Fatal(err)
	}
	got, err := l.read(context.Background())
	if err != nil || got != "00AA5501" {
		t.Fatal(got, err)
	}
}
func TestRejectStale(t *testing.T) {
	l := &link{replies: make(chan []byte, 1)}
	l.write = func(_ context.Context, p []byte) (int, error) {
		l.replies <- acs.Frame(0x80, 99, 99, []byte{1, 0x90, 0})
		return len(p), nil
	}
	if _, err := l.command(context.Background(), acs.Transfer, getUID()); err == nil {
		t.Fatal("accepted stale UID")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.read(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestReadOnceStartup(t *testing.T) {
	for _, tc := range []struct {
		name            string
		notify, present bool
	}{
		{"late detection", true, true}, {"missed notification", false, true}, {"empty", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &link{replies: make(chan []byte, 1), events: make(chan byte, 1)}
			checks := 0
			l.write = func(_ context.Context, p []byte) (int, error) {
				var reply []byte
				switch p[7] {
				case acs.Status:
					checks++
					reply = acs.Frame(0x81, p[5], p[5], nil)
					if checks == 1 || !tc.present {
						reply[14] = 2
						reply[len(reply)-2] ^= 2
					}
					if checks == 1 && tc.notify {
						l.events <- 3
					}
				case acs.PowerOn:
					reply = acs.Frame(0x80, p[5], p[5], []byte{0x3b, 0})
				case acs.Transfer:
					reply = acs.Frame(0x80, p[5], p[5], []byte{1, 2, 3, 4, 0x90, 0})
				default:
					t.Fatal("unexpected command")
				}
				l.replies <- reply
				return len(p), nil
			}
			grace := time.Duration(0)
			if tc.notify {
				grace = time.Second
			}
			got, err := l.readOnce(context.Background(), grace)
			if checks != 2 {
				t.Fatalf("status requests: %d", checks)
			}
			if tc.present {
				if err != nil || got != "01020304" {
					t.Fatal(got, err)
				}
			} else if !errors.Is(err, ErrNoCard) {
				t.Fatal(err)
			}
		})
	}
}
