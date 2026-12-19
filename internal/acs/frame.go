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

// Frame uses a big-endian envelope length and a little-endian CCID length.
// Only short APDUs on the contactless slot are needed for UID reads.
func Frame(cmd, seq, last byte, data []byte) []byte {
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
	Data         []byte
}

// Decode returns a nil reply without error only while a frame is incomplete.
func Decode(p []byte, cmd, seq byte) (*Reply, error) {
	if len(p) < 4 {
		return nil, nil
	}
	n := int(binary.BigEndian.Uint16(p[2:4]))
	if p[0] != 0x55 || p[1] != 0 || n < 10 || n > 4096 {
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
	if cmd == Status {
		want = 0x81
	}
	if p[7] != want || p[14]&0xc0 != 0 || p[14]&3 == 3 {
		return nil, fmt.Errorf("CCID response %02x status %02x error %02x", p[7], p[14], p[15])
	}
	if want == 0x80 && p[16] != 0 {
		return nil, errors.New("chained CCID response unsupported")
	}
	return &Reply{p[6], p[14] & 3, p[17 : len(p)-2]}, nil
}
