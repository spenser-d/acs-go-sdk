package reader

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func ExampleDevice_Wait() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	slots, err := ListUSBContext(ctx)
	if err != nil || len(slots) != 1 {
		return
	}
	uid, err := slots[0].Wait(ctx)
	if err == nil {
		fmt.Println(uid)
	}
}

func ExampleEvent_UIDBytes() {
	e := Event{UID: "0001A2B3"}
	data, _ := e.UIDBytes()
	fmt.Printf("% x\n", data)
	// Output: 00 01 a2 b3
}

func TestWaitCardAndErrors(t *testing.T) {
	got, err := waitForCard(t.Context(), "a", func(ctx context.Context, _ string, emit func(Event)) error {
		emit(newEvent(Device{State: StateRetrying}, "", ErrUnavailable))
		emit(newEvent(Device{State: StatePresent}, "00FF0102", nil))
		return ctx.Err()
	})
	if got != "00FF0102" || err != nil {
		t.Fatal(got, err)
	}
	e := newEvent(Device{}, "", APDUError(0x6a81))
	var apdu APDUError
	if e.ObservedAt.IsZero() || !errors.Is(e.Err, ErrCard) || !errors.As(e.Err, &apdu) || apdu != 0x6a81 {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, transport := range []string{TransportUSB, TransportBLE} {
		d := Device{ID: "test", Transport: transport}
		if _, err = d.Read(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if _, err = d.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err = d.Watch(ctx, func(Event) {}); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}
