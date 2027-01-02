package scard

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestReaderListHotplug(t *testing.T) {
	expected := []uint16{'A', 0, 'B', 0, 0}
	calls := 0
	buf, err := readerList(func(buf []uint16) (uint64, error) {
		calls++
		switch calls {
		case 1:
			return 3, nil
		case 2:
			return 5, errInsufficientBuffer
		case 3:
			return 7, nil
		default:
			return uint64(copy(buf, expected)), nil
		}
	})
	if err != nil || calls != 4 || !slices.Equal(buf, expected) {
		t.Fatal(calls, buf, err)
	}
}

func TestReaderListBounds(t *testing.T) {
	for _, tc := range []struct {
		size, copied     uint64
		readErr, wantErr error
		calls            int
	}{
		{0, 0, nil, nil, 1},
		{1 << 32, 0, nil, errSize, 1},
		{1, 2, nil, errSize, 2},
		{1, 0, ErrNoService, ErrNoService, 2},
		{1, 2, errInsufficientBuffer, errInsufficientBuffer, 6},
	} {
		calls := 0
		buf, err := readerList(func(buf []byte) (uint64, error) {
			calls++
			if buf == nil {
				return tc.size, nil
			}
			return tc.copied, tc.readErr
		})
		if buf != nil || calls != tc.calls || !errors.Is(err, tc.wantErr) {
			t.Fatal(tc, calls, buf, err)
		}
	}
}

func TestTimeout(t *testing.T) {
	for d, want := range map[time.Duration]uint32{0: 0, 1: 1, time.Millisecond: 1, time.Millisecond + 1: 2, time.Duration(1<<63 - 1): 0xfffffffe} {
		if got := timeout(d); got != want {
			t.Fatal(d, got, want)
		}
	}
}
