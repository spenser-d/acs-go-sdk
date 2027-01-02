# Hardware qualification

Run these checks on macOS, Windows and Linux before a production release.
Record the OS, architecture, adapter, PC/SC driver, reader firmware, negotiated BLE write capacity and tested commit.
Use non-sensitive test cards with stable UIDs. Keep card identifiers out of published logs.

1. Run `go test -race -shuffle=on ./...` and `go vet ./...`.
2. Connect two ACR122U readers. Set the ACR1555U-A1 to NFC reader mode.
3. Use `go run ./cmd/aimsctl list` and `go run ./cmd/aimsctl scan`. Verify slot roles.
4. Put a different card on each reader. Record insertion and removal times separately.
5. Run `go run ./cmd/aimsstress -ble "ID" -duration 6m`.
6. Lift and replace each card. Swap the USB cards. Check that each confirmed tag follows its card.
7. Remove a card during a read. Present an unsupported card and then a valid card. Check for unnecessary reconnects.
8. Disconnect Bluetooth and restore it. Confirm recovery without counting a stationary card twice.
9. Unplug a USB reader. Expect a failed run. Verify a nonzero exit code. Select the correct slot before restarting.
10. Repeat with sleep, resume and rapid cancellation during discovery and setup. Check the next scan and read.
11. Test an ATT MTU of 23. Expect `ErrWriteSize` if the driver reports a 20-byte limit.
    Repeat with a write capacity of at least 24 bytes. Check for a complete UID.
12. Repeat the stationary test overnight. Track memory, goroutines, D-Bus subscriptions and Windows handles after warm-up.
13. Compare every transition with the independent log. Investigate missed changes, duplicates and persistent resource growth.

The default harness uses two ACR122U slots and one BLE reader. Repeat `-usb "SLOT"` to select specific USB readers instead.
With explicit USB slots, BLE is optional. The harness assigns temporary tag numbers in memory.
An interruption, watcher failure, output error or missing healthy snapshot at the deadline fails the run.
A zero exit code alone cannot establish tap accuracy.

## Automated checks without readers

On Linux, install `dbus-daemon` to run `TestBlueZPrivateBus`. It starts a private bus and simulates the reader.
On Windows, the tests check the event token and pass data through a WinRT buffer.
These tests run with `go test ./...` on their respective platforms.

## Optional native checks

Set `ACS_TEST_PCSC=1` to exercise concurrent status calls and garbage collection against the local PC/SC service.
With no reader attached, this check uses a missing slot. It sends no card command.

Set `ACS_TEST_USB` or `ACS_TEST_BLE` to the exact ID of a reader with a stationary test card.
Use a card with a stable UID. Run the following command for 100 reads per selected reader.

```sh
go test -race -count=1 -timeout=4m -run 'TestNativeStatus|TestHardwareHeldCard' ./internal/scard ./pkg/reader
```

A skipped hardware check gives no evidence about that transport.
