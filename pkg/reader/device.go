package reader

import (
	"context"
	"encoding/hex"
	"fmt"
	"time"
)

// Read returns a confirmed UID using this device's transport.
func (d Device) Read(ctx context.Context) (string, error) {
	switch d.Transport {
	case TransportUSB:
		return ReadUSBContext(ctx, d.ID)
	case TransportBLE:
		return ReadBLE(ctx, d.ID)
	default:
		return "", fmt.Errorf("%w: transport %q", ErrUnsupported, d.Transport)
	}
}

// Watch monitors this reader with the transport's default options.
// The callback is synchronous. Do not block it.
func (d Device) Watch(ctx context.Context, emit func(Event)) error {
	switch d.Transport {
	case TransportUSB:
		return WatchUSB(ctx, d.ID, emit)
	case TransportBLE:
		return WatchBLE(ctx, d.ID, emit)
	default:
		return fmt.Errorf("%w: transport %q", ErrUnsupported, d.Transport)
	}
}

// Wait waits for a confirmed card, including a card already present.
func (d Device) Wait(ctx context.Context) (string, error) {
	switch d.Transport {
	case TransportUSB:
		return WaitUSB(ctx, d.ID)
	case TransportBLE:
		return WaitBLE(ctx, d.ID)
	default:
		return "", fmt.Errorf("%w: transport %q", ErrUnsupported, d.Transport)
	}
}

// WaitBLE keeps the connection open while waiting for a readable card.
// Set a deadline to limit retries when the device is offline.
func WaitBLE(ctx context.Context, id string) (string, error) {
	return waitForCard(ctx, id, WatchBLE)
}

func waitForCard(ctx context.Context, id string, watch func(context.Context, string, func(Event)) error) (string, error) {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	var uid string
	err := watch(child, id, func(e Event) {
		if uid == "" && e.State == StatePresent && e.UID != "" {
			uid = e.UID
			cancel()
		}
	})
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if uid != "" {
		return uid, nil
	}
	if err == nil {
		err = ErrNoCard
	}
	return "", err
}

// UIDBytes decodes a UID without losing leading zeros. An event without a
// card has no UID bytes.
func (e Event) UIDBytes() ([]byte, error) {
	if e.UID == "" {
		return nil, nil
	}
	return hex.DecodeString(e.UID)
}

func newEvent(d Device, uid string, err error) Event {
	e := Event{Device: d, UID: uid, Err: err, ObservedAt: time.Now()}
	if err != nil {
		e.Error = err.Error()
	}
	return e
}
