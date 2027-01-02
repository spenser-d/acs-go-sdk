// Package reader provides read-only NFC UID operations for ACS readers.
// Device IDs are local to the current host and transport.
package reader

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Device identifies one host-local reader. RSSI is the last advertised signal strength.
type Device struct {
	Transport string `json:"transport"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	State     string `json:"state,omitempty"`
	RSSI      int16  `json:"rssi_dbm,omitempty"`
}

// Event is a confirmed state or diagnostic. On recovery an empty UID
// means the slot is empty. Err and ObservedAt are local callback metadata.
type Event struct {
	Device
	UID        string    `json:"uid,omitempty"`
	Error      string    `json:"error,omitempty"`
	Err        error     `json:"-"`
	ObservedAt time.Time `json:"-"`
}

// Event and transport identifiers retain their original JSON values.
const (
	TransportUSB      = "pcsc"
	TransportBLE      = "ble"
	StateAdvertising  = "advertising"
	StateConnected    = "connected"
	StateRetrying     = "retrying"
	StatePresent      = "present"
	StateEmpty        = "empty"
	StateRecovered    = "recovered"
	StateReadError    = "read_error"
	StateUnavailable  = "unavailable"
	StateUnresponsive = "unresponsive"
	StateUnknown      = "unknown"
)

var (
	ErrNoCard      = errors.New("no card present")
	ErrCard        = errors.New("card command failed")
	ErrUnavailable = errors.New("reader unavailable")
	ErrUnsupported = errors.New("unsupported reader or transport")
	ErrBluetooth   = errors.New("BLE unavailable")
	ErrPermission  = errors.New("BLE access denied")
	ErrWriteSize   = errors.New("BLE write capacity too small")
)

// APDUError is the status word from an unsuccessful GET DATA response.
type APDUError uint16

func (e APDUError) Error() string { return fmt.Sprintf("GET DATA failed: %04X", uint16(e)) }
func (e APDUError) Unwrap() error { return ErrCard }

const errUSB6300 APDUError = 0x6300

func getUID() []byte { return []byte{0xff, 0xca, 0, 0, 0} }

func cardFailure(err error) bool {
	return errors.Is(err, ErrCard) || errors.Is(err, ErrUnstable) || errors.Is(err, ErrNoCard)
}

func uid(data []byte) (string, error) {
	n := len(data)
	if n < 2 {
		return "", errors.New("missing APDU status")
	}
	if data[n-2] != 0x90 || data[n-1] != 0 {
		return "", APDUError(uint16(data[n-2])<<8 | uint16(data[n-1]))
	}
	// NFC-A UIDs, NFC-B PUPIs and eight-byte card identifiers.
	switch n - 2 {
	case 4, 7, 8, 10:
	default:
		return "", fmt.Errorf("%w: invalid UID length: %d", ErrCard, n-2)
	}
	return strings.ToUpper(hex.EncodeToString(data[:n-2])), nil
}
