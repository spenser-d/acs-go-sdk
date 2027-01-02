package reader

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spenser-d/acs-go-sdk/internal/acs"
)

// Each backend owns its native handles from creation through teardown. Calls
// return only once callbacks have been detached or made harmless.
type scanFunc func(context.Context, func(Device)) error
type connectFunc func(context.Context, Device, *link, func() error) error

var scanner = make(chan struct{}, 1)

func discover(ctx context.Context, target string, scan scanFunc) ([]Device, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case scanner <- struct{}{}:
		defer func() { <-scanner }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	window, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	matches := map[string]Device{}
	var mu sync.Mutex
	err := scan(window, func(d Device) {
		if d.ID == "" || !strings.HasPrefix(strings.ToUpper(d.Name), "ACR1555") || (target != "" && !strings.EqualFold(target, d.ID)) {
			return
		}
		d.Transport, d.State = TransportBLE, StateAdvertising
		mu.Lock()
		defer mu.Unlock()
		if window.Err() != nil {
			return
		}
		matches[d.ID] = d
		if target != "" {
			stop()
		}
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil && (window.Err() == nil || !errors.Is(err, window.Err())) {
		return nil, err
	}
	mu.Lock()
	defer mu.Unlock()
	list := make([]Device, 0, len(matches))
	for _, d := range matches {
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list, nil
}

// ScanBLE lists advertising ACR1555 devices during an eight-second scan.
func ScanBLE(ctx context.Context) ([]Device, error) { return discover(ctx, "", nativeScan) }

func service(n int) string { return fmt.Sprintf("0000397%d-817c-48df-8db2-476a8134ede0", n) }

func open(ctx context.Context, id string, run func(*link, Device) error) error {
	return openWith(ctx, id, nativeScan, nativeConnect, run)
}

func openWith(ctx context.Context, id string, scan scanFunc, connect connectFunc, run func(*link, Device) error) error {
	matches, err := discover(ctx, id, scan)
	if err != nil {
		return err
	}
	if len(matches) == 0 {
		return fmt.Errorf("%w: reader not advertising", ErrUnavailable)
	}
	d := matches[0]
	l := newLink()
	setup, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return connect(setup, d, l, func() error {
		if err := setup.Err(); err != nil {
			return err
		}
		cancel() // session commands use their own deadlines
		if l.write == nil {
			return ErrUnavailable
		}
		if err := l.check(ctx); err != nil {
			return err
		}
		if err := checkWriteSize(l.capacity, len(acs.Frame(acs.Transfer, 0, 0, getUID()))); err != nil {
			return err
		}
		return run(l, d)
	})
}

func newLink() *link {
	return &link{replies: make(chan []byte, 32), events: make(chan byte, 1), overflow: make(chan struct{}, 1), lost: make(chan struct{}, 1)}
}

func (l *link) disconnected() {
	select {
	case l.lost <- struct{}{}:
	default:
	}
}

func (l *link) receive(ch int, data []byte) {
	switch ch {
	case 2:
		if len(data) == 0 || len(data) > acs.MaxFrame {
			l.disconnected()
			return
		}
		select {
		case l.replies <- append([]byte(nil), data...):
		default:
			select {
			case l.overflow <- struct{}{}:
			default:
			}
		}
	case 3:
		// Hints may coalesce. Each wakeup queries authoritative slot status.
		if len(data) == 2 && data[0] == 0x50 && (data[1] == 2 || data[1] == 3) {
			select {
			case l.events <- data[1]:
			default:
			}
		}
	}
}

func payloadSize(mtu uint16) int {
	if mtu <= 3 {
		return 0
	}
	return int(mtu) - 3
}
