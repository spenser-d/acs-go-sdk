// Package reader provides read-only NFC UID operations for ACS readers.
// Device IDs are local to the current host and transport.
package reader

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

type Device struct {
	Transport string `json:"transport"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	State     string `json:"state,omitempty"`
	RSSI      int16  `json:"rssi_dbm,omitempty"`
}
type Event struct {
	Device
	UID   string `json:"uid,omitempty"`
	Error string `json:"error,omitempty"`
}

var ErrNoCard = errors.New("no card present")

func getUID() []byte { return []byte{0xff, 0xca, 0, 0, 0} }

func uid(data []byte) (string, error) {
	n := len(data)
	if n < 2 {
		return "", errors.New("missing APDU status")
	}
	if data[n-2] != 0x90 || data[n-1] != 0 {
		return "", fmt.Errorf("GET DATA failed: %X", data[n-2:])
	}
	// NFC-A UIDs, NFC-B PUPIs and eight-byte card identifiers.
	switch n - 2 {
	case 4, 7, 8, 10:
	default:
		return "", fmt.Errorf("invalid UID length: %d", n-2)
	}
	return strings.ToUpper(hex.EncodeToString(data[:n-2])), nil
}
