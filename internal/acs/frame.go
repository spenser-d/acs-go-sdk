// Package acs implements the ACR1555 plain-mode contactless BLE envelope.
package acs

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	Status   byte = 0x65
	PowerOn  byte = 0x62
	Transfer byte = 0x6f
)

const (
	MaxBody  = 4096
	MaxFrame = MaxBody + 9
)

// Frame returns nil if the envelope would exceed MaxBody. It uses a big-endian envelope length and a little-endian CCID length.
// Only short APDUs on the contactless slot are needed for UID reads.
func Frame(cmd, seq, last byte, data []byte) []byte {
	if len(data) > MaxBody-10 {
		return nil
	}
	p := make([]byte, 19+len(data))
	p[0], p[5], p[6], p[7], p[13] = 0x55, seq, last, cmd, seq
	binary.BigEndian.PutUint16(p[2:], uint16(len(data)+10))
	binary.LittleEndian.PutUint32(p[8:], uint32(len(data)))
	copy(p[17:], data)
	p[len(p)-2] = xor(p[1 : len(p)-2])
	p[len(p)-1] = 0xaa
	return p
}

func xor(p []byte) (x byte) {
	for _, v := range p {
		x ^= v
	}
	return
}

type Reply struct {
	Last, Status byte
	Mute         bool
	Data         []byte
}

// Decode returns a nil reply without error only while a frame is incomplete.
func Decode(p []byte, cmd, seq byte) (*Reply, error) {
	if len(p) < 4 {
		return nil, nil
	}
	n := int(binary.BigEndian.Uint16(p[2:4]))
	if p[0] != 0x55 || p[1] != 0 || n < 10 || n > MaxBody {
		return nil, errors.New("invalid ACS header")
	}
	if len(p) < n+9 {
		return nil, nil
	}
	if len(p) != n+9 || p[len(p)-1] != 0xaa || xor(p[1:len(p)-1]) != 0 {
		return nil, errors.New("invalid ACS length, checksum or terminator")
	}
	if p[5] != seq || p[13] != seq || p[12] != 0 {
		return nil, fmt.Errorf("unexpected slot or sequence (expected %d, received %d/%d)", seq, p[5], p[13])
	}
	if binary.LittleEndian.Uint32(p[8:12]) != uint32(n-10) {
		return nil, errors.New("invalid CCID length")
	}
	want := byte(0x80)
	switch cmd {
	case Status:
		if n != 10 {
			return nil, errors.New("unexpected data in CCID slot status")
		}
		want = 0x81
	case PowerOn, Transfer:
	default:
		return nil, errors.New("unexpected CCID command")
	}
	// A failed ICC_MUTE on PowerOn or Transfer is a valid response.
	// Preserve sequence tracking and let the caller reconcile card presence.
	mute := want == 0x80 && p[14]&0xc0 == 0x40 && p[15] == 0xfe
	if p[7] != want || p[14]&0x3c != 0 || (p[14]&0xc0 != 0 && !mute) || p[14]&3 == 3 {
		return nil, fmt.Errorf("CCID response %02x status %02x error %02x", p[7], p[14], p[15])
	}
	if want == 0x80 && p[16] != 0 {
		return nil, errors.New("chained CCID response unsupported")
	}
	return &Reply{Last: p[6], Status: p[14] & 3, Mute: mute, Data: p[17 : len(p)-2]}, nil
}
