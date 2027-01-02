package reader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/spenser-d/acs-go-sdk/internal/acs"
)

const startupGrace = 1500 * time.Millisecond

type link struct {
	connected   func() (bool, error)
	write       func(context.Context, []byte) (int, error)
	capacity    int
	replies     chan []byte
	events      chan byte
	overflow    chan struct{}
	lost        chan struct{}
	seq, last   byte
	active      bool
	reactivated bool
}

// ErrReaderBusy indicates that this process already owns the BLE reader.
var ErrReaderBusy = errors.New("BLE reader already in use")

var (
	errOverflow    = errors.New("BLE queue overflow")
	errUnsolicited = errors.New("unexpected BLE reply outside command")
)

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
	key := strings.ToUpper(strings.TrimSpace(id))
	if _, busy := owners.LoadOrStore(key, struct{}{}); busy {
		return nil, ErrReaderBusy
	}
	return func() { owners.Delete(key) }, nil
}

// Called only between commands. No response bytes are valid before a write
// or after a complete reply, even if their sequence number happens to match.
func (l *link) check(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case <-l.lost:
		return ErrUnavailable
	case <-l.overflow:
		return errOverflow
	case <-l.replies:
		return errUnsolicited
	default:
		return nil
	}
}

func checkWriteSize(capacity, required int) error {
	if capacity > 0 && required > capacity {
		return fmt.Errorf("%w: need %d bytes, have %d", ErrWriteSize, required, capacity)
	}
	return nil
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
			return nil, ErrUnavailable
		}
	}
	if err := l.check(ctx); err != nil {
		return nil, err
	}
	p := acs.Frame(cmd, l.seq, l.last, data)
	if len(p) == 0 {
		return nil, errors.New("invalid ACS frame size")
	}
	if err := checkWriteSize(l.capacity, len(p)); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	n, err := l.write(ctx, p)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	if n != len(p) {
		return nil, io.ErrShortWrite
	}

	var buf []byte
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-l.lost:
			return nil, ErrUnavailable
		case <-l.overflow:
			return nil, errOverflow
		case part := <-l.replies:
			if len(part) == 0 || len(part) > acs.MaxFrame-len(buf) {
				return nil, errors.New("invalid BLE reply fragment size")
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

var errInactive = fmt.Errorf("%w: inactive card", ErrCard)

func cardStatus(r *acs.Reply) error {
	switch r.Status {
	case 2:
		return ErrNoCard
	case 1:
		return errInactive
	}
	if r.Mute {
		return fmt.Errorf("%w: card did not respond", ErrCard)
	}
	return nil
}

// Activate once. Repeated power cycles could change a randomized identifier.
func (l *link) read(ctx context.Context) (string, error) {
	l.active = false
	power, err := l.command(ctx, acs.PowerOn, nil)
	if err != nil {
		return "", err
	}
	if err := cardStatus(power); err != nil {
		return "", err
	}
	l.active = true
	return l.confirmActive(ctx)
}

func (l *link) confirmActive(ctx context.Context) (string, error) {
	return confirm(ctx, func() (string, error) {
		r, err := l.command(ctx, acs.Transfer, getUID())
		if err != nil {
			return "", err
		}
		if err := cardStatus(r); err != nil {
			return "", err
		}
		return uid(r.Data)
	}, func(err error) bool { return errors.Is(err, errUSB6300) })
}

// Notifications are hints. A stale removal notification must never generate
// an empty/present pair if the underlying slot has stayed occupied.
func (l *link) status(ctx context.Context, grace time.Duration) (byte, error) {
	r, err := l.command(ctx, acs.Status, nil)
	if err != nil {
		return 0, err
	}
	if r.Status != 2 || grace < 0 {
		return r.Status, nil
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	for {
		expired := false
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-l.lost:
			return 0, ErrUnavailable
		case <-l.overflow:
			return 0, errOverflow
		case <-l.replies:
			return 0, errUnsolicited
		case <-l.events:
			// A removal and the next insertion can share one wakeup.
		case <-timer.C:
			expired = true
		}
		r, err = l.command(ctx, acs.Status, nil)
		if err != nil {
			return 0, err
		}
		if expired || r.Status != 2 {
			return r.Status, nil
		}
	}
}

func (l *link) readOnce(ctx context.Context, grace time.Duration) (string, error) {
	status, err := l.status(ctx, grace)
	if err != nil {
		return "", err
	}
	if status == 2 {
		return l.empty()
	}
	// Reuse an active card across polls and on-demand calls. On a silent
	// swap, try a single reactivation before reporting a persistent fault.
	var value string
	if l.active && status == 0 {
		value, err = l.confirmActive(ctx)
		if !l.reactivated && (errors.Is(err, errInactive) || errors.Is(err, errUSB6300)) {
			st, e := l.status(ctx, settle)
			if e != nil {
				return "", e
			}
			if st == 2 {
				return l.empty()
			}
			l.reactivated = true
			value, err = l.read(ctx)
		}
	} else {
		value, err = l.read(ctx)
	}
	if err == nil {
		l.reactivated = false
		return value, nil
	}
	if !cardFailure(err) {
		return "", err
	}
	// Confirm removal independently. A card error alone cannot prove absence.
	st, e := l.status(ctx, settle)
	if e != nil {
		return "", e
	}
	if st == 2 {
		return l.empty()
	}
	if errors.Is(err, ErrNoCard) {
		return "", ErrUnstable
	}
	return "", err
}

func (l *link) empty() (string, error) {
	l.active, l.reactivated = false, false
	return "", ErrNoCard
}

// ReadBLE discovers, connects, reads one card and disconnects.
func ReadBLE(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	release, err := claimBLE(ctx, id)
	if err != nil {
		return "", err
	}
	defer release()
	var value string
	err = open(ctx, id, func(l *link, _ Device) error {
		var err error
		value, err = l.readOnce(ctx, startupGrace)
		return err
	})
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return value, err
}

func (l *link) watch(ctx context.Context, d Device, p *presence) error {
	return l.watchInterval(ctx, d, p, 2*time.Second)
}

func (l *link) watchInterval(ctx context.Context, d Device, p *presence, poll time.Duration) error {
	first := true
	for {
		grace := settle
		if first {
			grace = startupGrace
		} else if p.known && p.uid == "" && !p.failed {
			grace = -1
		}
		value, err := l.readOnce(ctx, grace)
		if errors.Is(err, ErrNoCard) {
			err = nil
		}
		if err != nil && !cardFailure(err) {
			return err
		}
		p.report(d, value, err)
		first = false
		delay := poll
		if p.failed {
			delay = recoveryInterval
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-l.lost:
			return ErrUnavailable
		case <-l.overflow:
			return errOverflow
		case <-l.replies:
			return errUnsolicited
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
	return WatchBLEWithOptions(ctx, id, BLEWatchOptions{}, emit)
}

// BLEWatchOptions controls polling when notifications are lost and the
// retry ceiling for unavailable readers. Zero uses 2 s and 30 s respectively.
type BLEWatchOptions struct {
	PollInterval      time.Duration
	MaxOfflineBackoff time.Duration
}

// WatchBLEWithOptions watches one reader and retries transient link errors.
func WatchBLEWithOptions(ctx context.Context, id string, opts BLEWatchOptions, emit func(Event)) error {
	if opts.PollInterval < 0 || opts.MaxOfflineBackoff < 0 {
		return errors.New("negative BLE timing option")
	}
	if emit == nil {
		return errors.New("missing event callback")
	}
	id = strings.TrimSpace(id)
	release, err := claimBLE(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	return reconnectWith(ctx, id, emit, open, opts)
}

func reconnect(ctx context.Context, id string, emit func(Event), connect session) error {
	return reconnectWith(ctx, id, emit, connect, BLEWatchOptions{})
}

func reconnectWith(ctx context.Context, id string, emit func(Event), connect session, opts BLEWatchOptions) error {
	if opts.PollInterval == 0 {
		opts.PollInterval = 2 * time.Second
	}
	if opts.MaxOfflineBackoff == 0 {
		opts.MaxOfflineBackoff = 30 * time.Second
	}
	const initialDelay = 250 * time.Millisecond
	delay := initialDelay
	p := presence{emit: func(e Event) {
		if ctx.Err() != nil {
			return
		}
		if e.State != StateReadError {
			delay = initialDelay
		}
		emit(e)
	}}
	device := Device{Transport: TransportBLE, ID: id}
	for ctx.Err() == nil {
		err := connect(ctx, id, func(l *link, d Device) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			device = d
			d.State = StateConnected
			emit(newEvent(d, "", nil))
			// Keep the last advertised name, ID and RSSI across reconnects.
			p.resuming = p.known
			p.failed = false // Report the first fault on each new connection.
			return l.watchInterval(ctx, d, &p, opts.PollInterval)
		})
		if ctx.Err() != nil {
			break
		}
		if err == nil {
			return nil
		}
		if errors.Is(err, ErrWriteSize) || errors.Is(err, ErrPermission) || errors.Is(err, ErrUnsupported) {
			return err
		}
		device.State = StateRetrying
		emit(newEvent(device, "", err))
		offline := errors.Is(err, ErrUnavailable) || errors.Is(err, ErrBluetooth)
		ceiling := 2 * time.Second
		if offline {
			ceiling = opts.MaxOfflineBackoff
		}
		delay = min(delay, ceiling)
		pause := delay
		if offline && pause >= 4 {
			pause -= rand.N(pause / 4)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
		delay += min(delay, ceiling-delay)
	}
	return ctx.Err()
}
