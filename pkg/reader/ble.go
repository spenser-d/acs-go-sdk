package reader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spenser-d/acs-go-sdk/internal/acs"
	bt "tinygo.org/x/bluetooth"
)

// Access is serialized by scanner. An initial failure (e.g. radio off) must be retryable.
var enabled bool
var scanner = make(chan struct{}, 1)

type found struct {
	Device
	address bt.Address
}

func discover(ctx context.Context, target string) ([]found, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	select {
	case scanner <- struct{}{}:
		defer func() { <-scanner }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !enabled {
		if err := bt.DefaultAdapter.Enable(); err != nil {
			return nil, err
		}
		enabled = true
	}
	var mu sync.Mutex
	matches := map[string]found{}
	err := scan(ctx, target != "", func(address bt.Address, name string, rssi int16) bool {
		if !strings.HasPrefix(strings.ToUpper(name), "ACR1555") {
			return false
		}
		id := address.String()
		if target != "" && !strings.EqualFold(id, target) {
			return false
		}
		mu.Lock()
		matches[id] = found{Device{"ble", id, name, "advertising", rssi}, address}
		mu.Unlock()
		return true
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	mu.Lock()
	defer mu.Unlock()
	list := make([]found, 0, len(matches))
	for _, r := range matches {
		list = append(list, r)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list, nil
}

// ScanBLE discovers nearby advertising ACR1555 readers for up to eight seconds.
func ScanBLE(ctx context.Context) ([]Device, error) {
	list, err := discover(ctx, "")
	if err != nil {
		return nil, err
	}
	result := make([]Device, len(list))
	for i, r := range list {
		result[i] = r.Device
	}
	return result, nil
}

func service(n int) bt.UUID {
	u, err := bt.ParseUUID(fmt.Sprintf("0000397%d-817c-48df-8db2-476a8134ede0", n))
	if err != nil {
		panic(err)
	}
	return u
}

type link struct {
	connected func() (bool, error)
	write     func([]byte) (int, error)
	replies   chan []byte
	events    chan byte
	overflow  chan struct{}
	seq, last byte
}

// ErrReaderBusy indicates that this process already owns the BLE reader.
var ErrReaderBusy = errors.New("Bluetooth reader already in use")

var owners sync.Map

// Keep ownership through disconnect and backoff. A second connection to
// the same peripheral can replace its notification handlers.
func claimBLE(ctx context.Context, id string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(id) == "" {
		return nil, errors.New("missing BLE identifier")
	}
	key := strings.ToUpper(id)
	if _, busy := owners.LoadOrStore(key, struct{}{}); busy {
		return nil, ErrReaderBusy
	}
	return func() { owners.Delete(key) }, nil
}

func open(ctx context.Context, id string, run func(*link, Device) error) error {
	matches, err := discover(ctx, id)
	if err != nil {
		return err
	}
	if len(matches) == 0 {
		return errors.New("reader not advertising")
	}
	match := matches[0]
	dev, err := bt.DefaultAdapter.Connect(match.address, bt.ConnectionParams{})
	if err != nil {
		return err
	}
	defer dev.Disconnect()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	services, err := dev.DiscoverServices([]bt.UUID{service(0)})
	if err != nil {
		return err
	}
	if len(services) != 1 {
		return errors.New("missing ACS reader service")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	chars, err := services[0].DiscoverCharacteristics([]bt.UUID{service(1), service(2), service(3)})
	if err != nil {
		return err
	}
	if len(chars) != 3 {
		return errors.New("missing ACS characteristics")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	l := &link{connected: dev.Connected, write: chars[0].WriteWithoutResponse, replies: make(chan []byte, 32), events: make(chan byte, 32), overflow: make(chan struct{}, 1)}
	fail := func() {
		select {
		case l.overflow <- struct{}{}:
		default:
		}
	}
	err = chars[1].EnableNotifications(func(p []byte) {
		select {
		case l.replies <- append([]byte(nil), p...):
		default:
			fail()
		}
	})
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	err = chars[2].EnableNotifications(func(p []byte) {
		if len(p) == 2 && p[0] == 0x50 && (p[1] == 2 || p[1] == 3) {
			select {
			case l.events <- p[1]:
			default:
				fail()
			}
		}
	})
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return run(l, match.Device)
}

// An overflow invalidates even a complete reply waiting in the queue.
func (l *link) check(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case <-l.overflow:
		return errors.New("BLE queue overflow")
	default:
		return nil
	}
}

// Each session has one owner. On any protocol error discard the connection.
func (l *link) command(ctx context.Context, cmd byte, data []byte) (*acs.Reply, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if l.connected != nil {
		ok, err := l.connected()
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errors.New("Bluetooth reader disconnected")
		}
	}
	if err := l.check(ctx); err != nil {
		return nil, err
	}
	p := acs.Frame(cmd, l.seq, l.last, data)
	n, err := l.write(p)
	if err != nil {
		return nil, err
	}
	if n != len(p) {
		return nil, io.ErrShortWrite
	}
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	var buf []byte
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, fmt.Errorf("ACS command %02x timed out", cmd)
		case <-l.overflow:
			return nil, errors.New("BLE queue overflow")
		case part := <-l.replies:
			if len(part) == 0 {
				return nil, errors.New("empty BLE reply fragment")
			}
			buf = append(buf, part...)
			r, err := acs.Decode(buf, cmd, l.seq)
			if err != nil {
				return nil, err
			}
			if r != nil {
				if err := l.check(ctx); err != nil {
					return nil, err
				}
				l.last = r.Last
				l.seq++
				return r, nil
			}
		}
	}
}

// Activate once. Repeated power cycles could change a randomized identifier.
func (l *link) read(ctx context.Context) (string, error) {
	power, err := l.command(ctx, acs.PowerOn, nil)
	if err != nil {
		return "", err
	}
	if power.Status != 0 {
		return "", ErrNoCard
	}
	return l.confirmActive(ctx)
}

func (l *link) confirmActive(ctx context.Context) (string, error) {
	return confirm(ctx, func() (string, error) {
		r, err := l.command(ctx, acs.Transfer, getUID())
		if err != nil {
			return "", err
		}
		if r.Status != 0 {
			return "", ErrNoCard
		}
		return uid(r.Data)
	}, func(error) bool { return false })
}

// Notifications are hints. A stale removal notification must never generate
// an empty/present pair if the underlying slot has stayed occupied.
func (l *link) status(ctx context.Context, grace time.Duration) (byte, error) {
	r, err := l.command(ctx, acs.Status, nil)
	if err != nil {
		return 0, err
	}
	if r.Status != 2 {
		return r.Status, nil
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-l.overflow:
			return 0, errors.New("BLE queue overflow")
		case ev := <-l.events:
			if ev != 3 {
				continue
			}
		case <-timer.C:
		}
		r, err = l.command(ctx, acs.Status, nil)
		if err != nil {
			return 0, err
		}
		return r.Status, nil
	}
}

func (l *link) readOnce(ctx context.Context, grace time.Duration) (string, error) {
	status, err := l.status(ctx, grace)
	if err != nil {
		return "", err
	}
	if status == 2 {
		return "", ErrNoCard
	}
	return l.read(ctx)
}

// ReadBLE discovers, connects, reads one card and disconnects.
func ReadBLE(ctx context.Context, id string) (string, error) {
	release, err := claimBLE(ctx, id)
	if err != nil {
		return "", err
	}
	defer release()
	var value string
	err = open(ctx, id, func(l *link, _ Device) error {
		var err error
		value, err = l.readOnce(ctx, 1500*time.Millisecond)
		return err
	})
	return value, err
}

func (l *link) watch(ctx context.Context, d Device, p *presence) error {
	first := true
	for {
		grace := settle
		if first {
			grace = 1500 * time.Millisecond
		}
		status, err := l.status(ctx, grace)
		if err != nil {
			return err
		}
		if status == 2 {
			p.report(d, "", nil)
		} else {
			// A swap can leave the slot active with no notification. Recheck
			// the UID on each poll without resetting an already active card.
			var value string
			if !first && status == 0 && p.uid != "" {
				value, err = l.confirmActive(ctx)
			} else {
				value, err = l.read(ctx)
			}
			if err != nil && !errors.Is(err, ErrUnstable) && !errors.Is(err, ErrNoCard) {
				return err
			}
			p.report(d, value, err)
		}
		first = false
		delay := 2 * time.Second
		if p.failed {
			delay = recoveryInterval
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-l.overflow:
			return errors.New("BLE queue overflow")
		case <-time.After(delay):
		case <-l.events:
		}
	}
}

type session func(context.Context, string, func(*link, Device) error) error

// WatchBLE preserves confirmed card state across connection loss. While
// offline, removing and replacing the same card is indistinguishable from
// leaving it in place. A recovered event is a snapshot, not a new tap.
func WatchBLE(ctx context.Context, id string, emit func(Event)) error {
	if emit == nil {
		return errors.New("missing event callback")
	}
	release, err := claimBLE(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	return reconnect(ctx, id, emit, open)
}

func reconnect(ctx context.Context, id string, emit func(Event), connect session) error {
	const initialDelay = 250 * time.Millisecond
	delay := initialDelay
	p := presence{emit: func(e Event) {
		if ctx.Err() != nil {
			return
		}
		if e.State != "read_error" {
			delay = initialDelay
		}
		emit(e)
	}}
	for ctx.Err() == nil {
		err := connect(ctx, id, func(l *link, d Device) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			d.State = "connected"
			emit(Event{Device: d})
			d.RSSI = 0
			if p.known {
				p.resuming = true
			}
			return l.watch(ctx, d, &p)
		})
		if ctx.Err() != nil {
			break
		}
		if err == nil {
			return nil
		}
		emit(Event{Device: Device{Transport: "ble", ID: id, State: "retrying"}, Error: err.Error()})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(2*delay, 2*time.Second)
	}
	return ctx.Err()
}
