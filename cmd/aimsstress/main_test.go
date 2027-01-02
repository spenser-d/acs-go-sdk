package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spenser-d/acs-go-sdk/pkg/reader"
)

func TestWatcherFailure(t *testing.T) {
	failure := errors.New("injected disconnect")
	failed := func(context.Context, string, func(reader.Event)) error { return failure }
	peer := func(ctx context.Context, _ string, _ func(reader.Event)) error { <-ctx.Done(); return ctx.Err() }
	var out bytes.Buffer
	err := monitor(t.Context(), time.Second, []target{{"USB-A", "a", failed}, {"BLE", "b", peer}}, &out)
	if !errors.Is(err, failure) || !strings.Contains(out.String(), `"state":"failed"`) {
		t.Fatal(err, out.String())
	}
}

func TestStressRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			state string
			uid   string
			ok    bool
		}{
			{"retrying", "", false}, {"empty", "", true}, {"present", "CAFEBABE", true},
			{"read_error", "", false}, {"present", "", false}, {"empty", "CAFEBABE", false},
			{"unresponsive", "", false}, {"connected", "", false}, {"unknown", "", false},
			{"recovered", "", true}, {"recovered", "CAFEBABE", true},
		} {
			var b bytes.Buffer
			watch := func(ctx context.Context, _ string, emit func(reader.Event)) error {
				emit(reader.Event{Device: reader.Device{State: reader.StatePresent}, UID: "CAFEBABE"})
				emit(reader.Event{Device: reader.Device{State: tc.state}, UID: tc.uid})
				<-ctx.Done()
				return ctx.Err()
			}
			err := monitor(t.Context(), time.Second, []target{{"USB-A", "test", watch}}, &b)
			if (err == nil) != tc.ok || strings.Contains(b.String(), "CAFEBABE") {
				t.Fatal(tc, err, b.String())
			}
		}
	})
}

type brokenOutput struct{}

func (brokenOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestBrokenOutput(t *testing.T) {
	watch := func(ctx context.Context, _ string, emit func(reader.Event)) error {
		emit(reader.Event{Device: reader.Device{State: "empty"}})
		<-ctx.Done()
		return ctx.Err()
	}
	if err := monitor(t.Context(), time.Second, []target{{"USB", "a", watch}}, brokenOutput{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}

func TestStressRunInterruptedBeforeDeadline(t *testing.T) {
	ctx, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	watch := func(ctx context.Context, _ string, emit func(reader.Event)) error {
		emit(reader.Event{Device: reader.Device{State: reader.StateEmpty}})
		interrupt()
		return ctx.Err()
	}
	var out bytes.Buffer
	err := monitor(ctx, time.Minute, []target{{"USB", "a", watch}}, &out)
	if !errors.Is(err, context.Canceled) || !strings.Contains(out.String(), `"state":"failed"`) {
		t.Fatal(err, out.String())
	}
}

func TestArgs(t *testing.T) {
	for _, args := range [][]string{nil, {"-usb", "x", "-usb", "x"}, {"-duration", "0s"}, {"-usb", "wrong"}} {
		if run(t.Context(), args, io.Discard) == nil {
			t.Fatal(args)
		}
	}
}
