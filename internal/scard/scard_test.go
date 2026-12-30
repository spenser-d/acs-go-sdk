package scard

import (
	"testing"
	"time"
)

func TestTimeout(t *testing.T) {
	for d, want := range map[time.Duration]uint32{0: 0, 1: 1, time.Millisecond: 1, time.Millisecond + 1: 2, time.Duration(1<<63 - 1): 0xfffffffe} {
		if got := timeout(d); got != want {
			t.Fatal(d, got, want)
		}
	}
}
