package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/spenser-d/acs-go-sdk/pkg/reader"
)

func TestUsage(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"--help"}, &out); err != nil || !strings.Contains(out.String(), "watch") {
		t.Fatal(err)
	}
	for _, action := range []string{"read", "wait", "watch"} {
		out.Reset()
		if err := run(t.Context(), []string{action, "--help"}, &out); err != nil || !strings.Contains(out.String(), action) {
			t.Fatal(action, err)
		}
	}
	for _, args := range [][]string{nil, {"read"}, {"read", "ble", ""}, {"watch", "bad", "reader"}, {"write", "usb", "name"}} {
		if run(context.Background(), args, &out) == nil {
			t.Fatal(args)
		}
	}
}

func TestCommands(t *testing.T) {
	list := func(context.Context) ([]reader.Device, error) { return []reader.Device{{ID: "test"}}, nil }
	read := func(d reader.Device, ctx context.Context) (string, error) { return "01020304", nil }
	wait := func(d reader.Device, ctx context.Context) (string, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("missing deadline")
		}
		return "05060708", nil
	}
	watch := func(ctx context.Context, d reader.Device, delay time.Duration, emit func(reader.Event)) error {
		if delay != time.Second {
			t.Fatal(delay)
		}
		d.State = "empty"
		emit(reader.Event{Device: d})
		return ctx.Err()
	}
	ops := operations{list, list, read, wait, watch}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"list"}, `"id":"test"`}, {[]string{"scan"}, `"id":"test"`},
		{[]string{"read", "usb", "slot"}, `"name":"slot"`}, {[]string{"read", "ble", "radio"}, `"uid":"01020304"`},
		{[]string{"wait", "--timeout", "30s", "ble", "radio"}, `"uid":"05060708"`},
		{[]string{"watch", "--removal-delay=1s", "usb", "slot"}, `"state":"empty"`},
	} {
		var out bytes.Buffer
		err := execute(t.Context(), tc.args, &out, ops)
		if err != nil || !strings.Contains(out.String(), tc.want) {
			t.Fatal(tc, err, out.String())
		}
	}
	for _, args := range [][]string{{"wait", "-timeout=-1s", "usb", "x"}, {"watch", "-removal-delay=1s", "ble", "x"}, {"watch", "-removal-delay=-1s", "usb", "x"}} {
		if execute(t.Context(), args, io.Discard, ops) == nil {
			t.Fatal(args)
		}
	}
	if err := execute(t.Context(), []string{"watch", "-removal-delay=1s", "usb", "s"}, brokenWriter{}, ops); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
