package reader

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spenser-d/acs-go-sdk/internal/scard"
)

func supported(name string) bool {
	if strings.ContainsRune(name, 0) {
		return false
	}
	s := strings.ToUpper(strings.TrimSpace(name))
	for _, prefix := range []string{"ADVANCED CARD SYSTEMS, LTD.", "ADVANCED CARD SYSTEMS, LTD", "ADVANCED CARD SYSTEMS LTD.", "ADVANCED CARD SYSTEMS LTD", "ADVANCED CARD SYSTEMS", "ACS"} {
		if strings.HasPrefix(s, prefix+" ") {
			s = strings.TrimSpace(s[len(prefix):])
			break
		}
	}
	s = strings.TrimPrefix(s, "ACS ")
	for _, word := range strings.FieldsFunc(s, func(r rune) bool { return r < 'A' || r > 'Z' }) {
		if word == "ICC" || word == "CONTACT" || strings.HasPrefix(word, "SAM") {
			return false
		}
	}
	return strings.HasPrefix(s, "ACR122U") || strings.HasPrefix(s, "ACR1555")
}

func state(s scard.StateFlag) string {
	switch {
	case s&(scard.StateUnknown|scard.StateUnavailable) != 0:
		return StateUnavailable
	case s&scard.StateMute != 0:
		return StateUnresponsive
	case s&scard.StateEmpty != 0:
		return StateEmpty
	case s&scard.StatePresent != 0:
		return StatePresent
	}
	return StateUnknown
}

type usbContext interface {
	ListReaders() ([]string, error)
	Status(string, scard.StateFlag, time.Duration) (scard.StateFlag, error)
	Transmit(string, []byte) ([]byte, error)
	Cancel()
	Release()
}

// Cancel wakes a pending status wait. Wait for the callback before freeing
// the native handle so cancellation cannot hit a recycled context.
func releaseOnCancel(ctx context.Context, c usbContext) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(done); c.Cancel() })
	return func() {
		if !stop() {
			<-done
		}
		c.Release()
	}
}

// ListUSB lists matching PC/SC slots. Verify physical roles after reconnect.
func ListUSB() ([]Device, error) { return ListUSBContext(context.Background()) }

// ListUSBContext lists contactless slots with cancellation between driver calls.
func ListUSBContext(ctx context.Context) ([]Device, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, err := scard.EstablishContext()
	if err != nil {
		return nil, usbError(err)
	}
	defer releaseOnCancel(ctx, c)()
	return listSlots(ctx, c)
}

func listSlots(ctx context.Context, c usbContext) ([]Device, error) {
	names, err := c.ListReaders()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, scard.ErrNoReadersAvailable) {
		return nil, nil
	}
	if err != nil {
		return nil, usbError(err)
	}
	var result []Device
	for _, name := range names {
		if !supported(name) {
			continue
		}
		flags, e := c.Status(name, scard.StateUnaware, 0)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(e, scard.ErrUnknownReader) || errors.Is(e, scard.ErrReaderUnavailable) {
			// A slot can disappear between enumeration and the status call.
			// Keep the other readers usable.
			continue
		}
		if e != nil {
			return nil, usbError(e)
		}
		result = append(result, Device{Transport: TransportUSB, ID: name, Name: name, State: state(flags)})
	}
	return result, nil
}

func usbError(err error) error {
	for _, cause := range []error{scard.ErrUnknownReader, scard.ErrReaderUnavailable, scard.ErrNoService, scard.ErrServiceStopped, scard.ErrNoReadersAvailable} {
		if errors.Is(err, cause) {
			return fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
	}
	return err
}

func transmit(c usbContext, id string) (string, error) {
	data, err := c.Transmit(id, getUID())
	if err != nil {
		return "", usbError(err)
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
		return "", ErrUnsupported
	}
	c, err := scard.EstablishContext()
	if err != nil {
		return "", usbError(err)
	}
	defer releaseOnCancel(ctx, c)()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return readSlot(ctx, &pcscSlot{ctx: c, id: id})
}

func readSlot(ctx context.Context, slot slotSource) (string, error) {
	flags, err := slot.next(0)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	switch s := state(flags); s {
	case StateEmpty:
		return "", ErrNoCard
	case StateUnavailable:
		return "", ErrUnavailable
	case StateUnresponsive:
		return "", fmt.Errorf("%w: slot %s", ErrCard, s)
	case StatePresent:
		value, readErr := slot.read(ctx)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if readErr != nil && !cardFailure(readErr) && !transientUSB(readErr) {
			return "", readErr
		}
		stable, err := stillPresent(ctx, slot, flags>>16)
		if err != nil {
			return "", err
		}
		if !stable {
			return "", ErrUnstable
		}
		if readErr != nil {
			return "", readErr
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
		transient := transientUSB(err)
		if !cardFailure(err) && !transient {
			return "", err
		}
		delay := 100 * time.Millisecond
		if errors.Is(err, ErrCard) && !transient {
			delay = recoveryInterval
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(delay):
		}
	}
}

func transientUSB(err error) bool {
	for _, cause := range []error{scard.ErrNoSmartcard, scard.ErrRemovedCard, scard.ErrResetCard, scard.ErrUnpoweredCard, scard.ErrNotReady, scard.ErrUnresponsiveCard, scard.ErrSharingViolation, errUSB6300} {
		if errors.Is(err, cause) {
			return true
		}
	}
	return false
}

func confirmUSB(ctx context.Context, c usbContext, id string) (string, error) {
	return withSlot(ctx, id, func() (string, error) {
		return confirm(ctx, func() (string, error) { return transmit(c, id) }, transientUSB)
	})
}

type slotSource interface {
	next(time.Duration) (scard.StateFlag, error)
	read(context.Context) (string, error)
}

type pcscSlot struct {
	ctx     usbContext
	id      string
	current scard.StateFlag
}

func (s *pcscSlot) read(ctx context.Context) (string, error) { return confirmUSB(ctx, s.ctx, s.id) }

// A fresh snapshot on timeout reconciles changes even when a driver misses
// a notification. These status checks do not themselves send any card command.
func (s *pcscSlot) next(wait time.Duration) (scard.StateFlag, error) {
	flags, err := s.ctx.Status(s.id, s.current, wait)
	if errors.Is(err, scard.ErrTimeout) {
		flags, err = s.ctx.Status(s.id, scard.StateUnaware, 0)
	}
	if err != nil {
		return 0, usbError(err)
	}
	s.current = flags &^ scard.StateChanged
	return s.current, nil
}

// A placement change invalidates the sample. Losing the reader invalidates
// the slot itself, even if a device with the same name immediately appears.
func stillPresent(ctx context.Context, slot slotSource, counter scard.StateFlag) (bool, error) {
	fresh, err := slot.next(0)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		return false, err
	}
	if state(fresh) == StateUnavailable {
		return false, ErrUnavailable
	}
	return state(fresh) == StatePresent && fresh>>16 == counter, nil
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
		return ErrUnsupported
	}
	c, err := scard.EstablishContext()
	if err != nil {
		return usbError(err)
	}
	defer releaseOnCancel(ctx, c)()
	return watchSlotDelay(ctx, id, &pcscSlot{ctx: c, id: id}, emit, opts.RemovalDelay)
}

func watchSlot(ctx context.Context, id string, slot slotSource, emit func(Event)) error {
	return watchSlotDelay(ctx, id, slot, emit, settle)
}

func watchSlotDelay(ctx context.Context, id string, slot slotSource, emit func(Event), removalDelay time.Duration) error {
	const reconcile = 200 * time.Millisecond
	d := Device{Transport: TransportUSB, Name: id, ID: id}
	p := presence{emit: func(e Event) {
		if ctx.Err() == nil {
			emit(e)
		}
	}}
	stop := func(err error) error {
		if errors.Is(err, ErrUnavailable) {
			d.State = StateUnavailable
			p.emit(newEvent(d, "", err))
		}
		return err
	}
	var previous string
	var counter scard.StateFlag
	var changed, nextRead, failedSince time.Time
	wait := time.Duration(0)
	for ctx.Err() == nil {
		flags, err := slot.next(wait)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return stop(err)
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
		case StateUnavailable:
			return stop(ErrUnavailable)
		case StateEmpty:
			failedSince = time.Time{}
			if p.known && p.uid != "" && now.Sub(changed) < removalDelay {
				wait = min(reconcile, removalDelay-now.Sub(changed))
				continue
			}
			p.report(d, "", nil)
		case StatePresent:
			if !transition && now.Before(nextRead) {
				continue
			}
			value, readErr := slot.read(ctx)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(readErr, ErrUnavailable) {
				return stop(readErr)
			}
			stable, e := stillPresent(ctx, slot, counter)
			if e != nil {
				return stop(e)
			}
			if !stable {
				previous = ""
				wait = 0
				continue
			}
			if errors.Is(readErr, errUSB6300) && p.uid != "" && removalDelay > settle {
				if failedSince.IsZero() {
					failedSince = time.Now()
				}
				if remaining := removalDelay - time.Since(failedSince); remaining > 0 {
					wait = min(reconcile, remaining)
					nextRead = time.Now().Add(wait)
					continue
				}
			} else {
				failedSince = time.Time{}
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
