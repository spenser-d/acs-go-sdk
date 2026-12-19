package reader

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ebfe/scard"
)

func supported(name string) bool {
	s := strings.TrimPrefix(strings.ToUpper(name), "ACS ")
	return (strings.HasPrefix(s, "ACR122U") || strings.HasPrefix(s, "ACR1555")) && !strings.Contains(s, "SAM")
}
func state(s scard.StateFlag) string {
	switch {
	case s&(scard.StateUnknown|scard.StateUnavailable) != 0:
		return "unavailable"
	case s&scard.StateMute != 0:
		return "unresponsive"
	case s&scard.StateEmpty != 0:
		return "empty"
	case s&scard.StatePresent != 0:
		return "present"
	}
	return "unknown"
}

func device(s scard.ReaderState) Device {
	return Device{Transport: "pcsc", Name: s.Reader, ID: s.Reader, State: state(s.EventState)}
}

// ListUSB lists matching PC/SC slots. Some drivers also expose Bluetooth or
// unlabelled SAM slots. Verify physical roles after reconnecting.
func ListUSB() ([]Device, error) {
	c, err := scard.EstablishContext()
	if err != nil {
		return nil, err
	}
	defer c.Release()
	names, err := c.ListReaders()
	if errors.Is(err, scard.ErrNoReadersAvailable) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var slots []scard.ReaderState
	for _, name := range names {
		if supported(name) {
			slots = append(slots, scard.ReaderState{Reader: name})
		}
	}
	if len(slots) == 0 {
		return nil, nil
	}
	if err = c.GetStatusChange(slots, 0); err != nil {
		return nil, err
	}
	var result []Device
	for _, s := range slots {
		result = append(result, device(s))
	}
	return result, nil
}

// The ACR122U can return 6300 immediately before a temporary loss of
// card contact. Only WaitUSB retries this status across placements.
var errUSB6300 = errors.New("GET DATA failed: 6300")

func transmit(c *scard.Context, id string) (string, error) {
	card, err := c.Connect(id, scard.ShareShared, scard.ProtocolAny)
	if err != nil {
		return "", err
	}
	defer card.Disconnect(scard.LeaveCard)
	data, err := card.Transmit(getUID())
	if err != nil {
		return "", err
	}
	if len(data) == 2 && data[0] == 0x63 && data[1] == 0 {
		return "", errUSB6300
	}
	return uid(data)
}

// ReadUSB returns the UID from one explicit contactless PC/SC slot.
func ReadUSB(id string) (string, error) {
	return ReadUSBContext(context.Background(), id)
}

// ReadUSBContext checks cancellation between PC/SC calls and during retries.
// A native driver call already in progress must finish before this returns.
func ReadUSBContext(ctx context.Context, id string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !supported(id) {
		return "", errors.New("select an ACS contactless reader")
	}
	c, err := scard.EstablishContext()
	if err != nil {
		return "", err
	}
	defer c.Release()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	slot := &pcscSlot{ctx: c, id: id}
	flags, err := slot.next(0)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	switch s := state(flags); s {
	case "empty":
		return "", ErrNoCard
	case "present":
		value, err := slot.read(ctx)
		if err != nil {
			return "", err
		}
		stable, err := stillPresent(ctx, slot, flags>>16)
		if err != nil {
			return "", err
		}
		if !stable {
			return "", ErrUnstable
		}
		return value, nil
	default:
		return "", fmt.Errorf("slot %s", s)
	}
}

// WaitUSB waits for the next confirmed UID, which may belong to a different
// card after a dropout. Use a context deadline to limit the wait.
func WaitUSB(ctx context.Context, id string) (string, error) {
	return waitUSB(ctx, func() (string, error) { return ReadUSBContext(ctx, id) })
}

func waitUSB(ctx context.Context, read func() (string, error)) (string, error) {
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		v, err := read()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err == nil {
			return v, nil
		}
		if !errors.Is(err, ErrNoCard) && !errors.Is(err, ErrUnstable) && !errors.Is(err, errUSB6300) && !transientUSB(err) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func transientUSB(err error) bool {
	switch err {
	case scard.ErrNoSmartcard, scard.ErrRemovedCard, scard.ErrResetCard,
		scard.ErrNotReady, scard.ErrUnresponsiveCard, scard.ErrSharingViolation:
		return true
	}
	return false
}

func confirmUSB(ctx context.Context, c *scard.Context, id string) (string, error) {
	return withSlot(ctx, id, func() (string, error) {
		return confirm(ctx, func() (string, error) { return transmit(c, id) }, transientUSB)
	})
}

type slotSource interface {
	next(time.Duration) (scard.StateFlag, error)
	read(context.Context) (string, error)
}

type pcscSlot struct {
	ctx     *scard.Context
	id      string
	current scard.StateFlag
}

func (s *pcscSlot) read(ctx context.Context) (string, error) { return confirmUSB(ctx, s.ctx, s.id) }

// A fresh snapshot on timeout reconciles changes even when a driver misses
// a notification. These status checks do not themselves send any card command.
func (s *pcscSlot) next(wait time.Duration) (scard.StateFlag, error) {
	slots := []scard.ReaderState{{Reader: s.id, CurrentState: s.current}}
	err := s.ctx.GetStatusChange(slots, wait)
	if errors.Is(err, scard.ErrTimeout) {
		slots[0].CurrentState = scard.StateUnaware
		err = s.ctx.GetStatusChange(slots, 0)
	}
	if err != nil {
		return 0, err
	}
	s.current = slots[0].EventState &^ scard.StateChanged
	return s.current, nil
}

// Discard both successes and errors if they belong to an earlier placement.
func stillPresent(ctx context.Context, slot slotSource, counter scard.StateFlag) (bool, error) {
	fresh, err := slot.next(0)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		return false, err
	}
	return state(fresh) == "present" && fresh>>16 == counter, nil
}

// WatchUSB reports confirmed transitions and stops if a slot disappears.
// The callback runs synchronously. Keep it short so the reader can keep up.
func WatchUSB(ctx context.Context, id string, emit func(Event)) error {
	return WatchUSBWithOptions(ctx, id, USBWatchOptions{}, emit)
}

// USBWatchOptions controls how long the slot must stay empty to confirm
// removal. Zero selects 40 ms. A longer delay can hide brief same-card taps.
type USBWatchOptions struct {
	RemovalDelay time.Duration
}

// WatchUSBWithOptions monitors a slot with an application-specific removal delay.
// A different confirmed UID always replaces the previous card immediately.
func WatchUSBWithOptions(ctx context.Context, id string, opts USBWatchOptions, emit func(Event)) error {
	if opts.RemovalDelay < 0 {
		return errors.New("negative removal delay")
	}
	if opts.RemovalDelay == 0 {
		opts.RemovalDelay = settle
	}
	if emit == nil {
		return errors.New("missing event callback")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !supported(id) {
		return errors.New("select an ACS contactless reader")
	}
	c, err := scard.EstablishContext()
	if err != nil {
		return err
	}
	defer c.Release()
	return watchSlotDelay(ctx, id, &pcscSlot{ctx: c, id: id}, emit, opts.RemovalDelay)
}

func watchSlot(ctx context.Context, id string, slot slotSource, emit func(Event)) error {
	return watchSlotDelay(ctx, id, slot, emit, settle)
}

func watchSlotDelay(ctx context.Context, id string, slot slotSource, emit func(Event), removalDelay time.Duration) error {
	const reconcile = 200 * time.Millisecond
	d := Device{Transport: "pcsc", Name: id, ID: id}
	p := presence{emit: func(e Event) {
		if ctx.Err() == nil {
			emit(e)
		}
	}}
	var previous string
	var counter scard.StateFlag
	var changed, nextRead time.Time
	wait := time.Duration(0)
	for ctx.Err() == nil {
		flags, err := slot.next(wait)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		now := time.Now()
		wait = reconcile
		current := state(flags)
		transition := current != previous || counter != flags>>16
		if transition {
			previous, counter, changed = current, flags>>16, now
			nextRead = time.Time{}
		}
		switch current {
		case "unavailable":
			d.State = current
			emit(Event{Device: d})
			return errors.New("reader unavailable")
		case "empty":
			if p.known && p.uid != "" && now.Sub(changed) < removalDelay {
				wait = min(reconcile, removalDelay-now.Sub(changed))
				continue
			}
			p.report(d, "", nil)
		case "present":
			if !transition && now.Before(nextRead) {
				continue
			}
			value, readErr := slot.read(ctx)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			stable, e := stillPresent(ctx, slot, counter)
			if e != nil {
				return e
			}
			if !stable {
				previous = ""
				wait = 0
				continue
			}
			if readErr != nil {
				nextRead = time.Now().Add(recoveryInterval)
			} else {
				// A driver may coalesce a removal and insertion without
				// incrementing its counter. Reconfirm a held UID periodically.
				nextRead = time.Now().Add(2 * time.Second)
			}
			p.report(d, value, readErr)
		default:
			if now.Sub(changed) < recoveryInterval {
				continue
			}
			p.report(d, "", fmt.Errorf("slot %s", current))
		}
	}
	return ctx.Err()
}
