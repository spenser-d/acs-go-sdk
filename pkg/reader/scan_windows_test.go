package reader

import (
	"errors"
	"testing"

	gatt "github.com/saltosystems/winrt-go/windows/devices/bluetooth/genericattributeprofile"
)

func TestWinRTStatus(t *testing.T) {
	if checkGATT(gatt.GattCommunicationStatusSuccess, nil) != nil {
		t.Fatal("success rejected")
	}
	if !errors.Is(checkGATT(gatt.GattCommunicationStatusAccessDenied, nil), ErrPermission) {
		t.Fatal("permission error lost")
	}
	if winUUID(1).Data1 != 0x3971 || winUUID(2) == winUUID(3) {
		t.Fatal("invalid ACS UUID")
	}
}
