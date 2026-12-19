package reader

import (
	"context"
	"errors"
	"time"
)

// Confirmation applies to one reader at a time. Never compare UIDs between slots.
const (
	settle           = 40 * time.Millisecond
	attempts         = 4
	recoveryInterval = time.Second
)

var ErrUnstable = errors.New("could not confirm a stable card UID")

// confirm requires consecutive matching samples. A card-level failure clears
// the candidate. Transport and framing errors invalidate the session immediately.
func confirm(ctx context.Context, sample func() (string, error), retryable func(error) bool) (string, error) {
	var previous string
	var last error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(settle):
			}
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		value, err := sample()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil {
			if !retryable(err) {
				return "", err
			}
			last = err
			previous = ""
			continue
		}
		if value != "" && value == previous {
			return value, nil
		}
		previous = value
		last = nil
	}
	return "", errors.Join(ErrUnstable, last)
}

// presence survives BLE reconnects. An outage alone does not prove removal.
type presence struct {
	emit     func(Event)
	known    bool
	uid      string
	failed   bool
	resuming bool
}

func (p *presence) report(d Device, value string, err error) {
	if err != nil {
		if !p.failed {
			d.State = "read_error"
			p.emit(Event{Device: d, Error: err.Error()})
		}
		p.failed = true
		return
	}
	if p.known && p.uid == value {
		if p.failed || p.resuming {
			d.State = "recovered"
			p.emit(Event{Device: d, UID: value})
		}
		p.failed, p.resuming = false, false
		return
	}
	// A different, confirmed UID can arrive without an intermediate empty state.
	if p.uid != "" && value != "" {
		d.State = "empty"
		p.emit(Event{Device: d})
	}
	p.known, p.uid, p.failed, p.resuming = true, value, false, false
	d.State = "empty"
	if value != "" {
		d.State = "present"
	}
	p.emit(Event{Device: d, UID: value})
}
