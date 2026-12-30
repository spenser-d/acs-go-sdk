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
			ok    bool
		}{{"retrying", false}, {"empty", true}, {"present", true}, {"read_error", false}} {
			var b bytes.Buffer
			watch := func(ctx context.Context, _ string, emit func(reader.Event)) error {
				emit(reader.Event{Device: reader.Device{State: tc.state}, UID: "CAFEBABE"})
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

func TestArgs(t *testing.T) {
	for _, args := range [][]string{nil, {"-usb", "x", "-usb", "x"}, {"-duration", "0s"}, {"-usb", "wrong"}} {
		if run(t.Context(), args, io.Discard) == nil {
			t.Fatal(args)
		}
	}
}
