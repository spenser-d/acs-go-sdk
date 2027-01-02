package acs

import (
	"encoding/hex"
	"testing"
)

func raw(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// Generated with the unchanged ble_read.frame function.
func TestPythonFrames(t *testing.T) {
	for _, c := range []struct {
		cmd, seq, last byte
		data, want     string
	}{
		{Status, 0, 0, "", "5500000a000000650000000000000000006faa"},
		{PowerOn, 1, 0, "", "5500000a0001006200000000000100000068aa"},
		{Transfer, 2, 1, "ffca000000", "5500000f0002016f050000000002000000ffca00000051aa"},
	} {
		if got := hex.EncodeToString(Frame(c.cmd, c.seq, c.last, raw(c.data))); got != c.want {
			t.Errorf("got %s want %s", got, c.want)
		}
	}
}
func TestDecode(t *testing.T) {
	p := raw("5500000a0000008100000000000002000089aa")
	for i := 0; i < len(p); i++ {
		if r, err := Decode(p[:i], Status, 0); r != nil || err != nil {
			t.Fatalf("incomplete at %d", i)
		}
	}
	r, err := Decode(p, Status, 0)
	if err != nil || r == nil || r.Status != 2 {
		t.Fatal(r, err)
	}
	for _, pos := range []int{0, 1, 5, 7, 8, 12, 13, 14, 17, 18} {
		b := append([]byte(nil), p...)
		b[pos] ^= 0x40
		if pos != 17 {
			b[17] = xor(b[1:17])
		}
		if _, err := Decode(b, Status, 0); err == nil {
			t.Errorf("accepted bad field at %d", pos)
		}
	}
}
func FuzzDecode(f *testing.F) {
	f.Add(raw("5500000a0000008100000000000002000089aa"), Status, byte(0))
	f.Add(Frame(0x80, 255, 1, []byte{1, 2, 3, 4, 0x90, 0}), Transfer, byte(255))
	f.Fuzz(func(t *testing.T, p []byte, cmd, seq byte) {
		r, err := Decode(p, cmd, seq)
		if r == nil {
			if err == nil && len(p) >= MaxFrame {
				t.Fatal("incomplete frame at maximum length")
			}
			return
		}
		if err != nil || len(p) != len(r.Data)+19 || len(p) > MaxFrame || r.Status > 2 || p[5] != seq || p[13] != seq || cmd == Status && len(r.Data) != 0 {
			t.Fatal("invalid decoded reply")
		}
	})
}

func TestRejectUnexpectedStatusData(t *testing.T) {
	if _, err := Decode(Frame(0x81, 0, 0, []byte{1}), Status, 0); err == nil {
		t.Fatal("accepted data in slot status")
	}
	if _, err := Decode(Frame(0x80, 0, 0, nil), 0xff, 0); err == nil {
		t.Fatal("accepted unknown command")
	}
}

func TestLengthBoundary(t *testing.T) {
	if Frame(Transfer, 0, 0, make([]byte, 65526)) != nil {
		t.Fatal("truncated envelope")
	}
	if Frame(Transfer, 0, 0, make([]byte, MaxBody-10)) == nil {
		t.Fatal("rejected maximum")
	}
}
