package reader_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/spenser-d/acs-go-sdk/pkg/reader"
)

// Run only on explicitly selected hardware. Never log a card identifier.
func TestHardwareHeldCard(t *testing.T) {
	for _, tc := range []struct{ transport, variable string }{
		{reader.TransportUSB, "ACS_TEST_USB"},
		{reader.TransportBLE, "ACS_TEST_BLE"},
	} {
		t.Run(tc.transport, func(t *testing.T) {
			id := os.Getenv(tc.variable)
			if id == "" {
				t.Skip("set " + tc.variable + " to a reader ID with a stable test card")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			d := reader.Device{ID: id, Transport: tc.transport}
			read := d.Wait
			if d.Transport == reader.TransportBLE {
				s, err := reader.OpenBLE(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := s.Close(); err != nil {
						t.Error(err)
					}
				}()
				read = s.Read
			}
			var first string
			for i := range 100 {
				value, err := read(ctx)
				if err != nil {
					t.Fatalf("read %d: %v", i+1, err)
				}
				if value == "" || i > 0 && value != first {
					t.Fatalf("read %d: missing or changed UID", i+1)
				}
				first = value
			}
		})
	}
}
