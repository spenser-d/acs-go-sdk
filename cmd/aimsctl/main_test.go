package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestUsage(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"--help"}, &out); err != nil || !strings.Contains(out.String(), "watch") {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"read"}, {"read", "ble", ""}, {"watch", "bad", "reader"}, {"write", "usb", "name"}} {
		if run(context.Background(), args, &out) == nil {
			t.Fatal(args)
		}
	}
}
