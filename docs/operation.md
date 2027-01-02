# Reader operation

## Install a specific build

Use a published commit ID in place of `main` to select a fixed version.
Keep the resulting module version and checksums in your application.
For a local checkout, run `go build ./cmd/aimsctl`. Use a local Go module replacement to test unpublished changes in another application.

## CLI

Use the ID from the same computer and transport. Quote names that contain spaces.
The CLI prints one JSON object per line. Read, wait and watch output can contain card identifiers.

```sh
aimsctl list
aimsctl scan
aimsctl read -timeout 10s usb "SLOT"
aimsctl wait -timeout 30s ble "ID"
aimsctl watch -removal-delay 1s usb "SLOT"
aimsctl watch ble "ID"
```

Use Ctrl+C or SIGTERM to stop `watch`. An interrupted `read`, `wait`, `list` or `scan` returns a nonzero exit code.
The USB name identifies a PC/SC slot.
A one-shot BLE command can have an empty name. Use the scan result for its advertised name.

## SDK

Use a device from `ListUSBContext` or `ScanBLE`. Its transport is `TransportUSB` (JSON `pcsc`) or `TransportBLE` (JSON `ble`).

- Use `Device.Read` for one confirmed read. The result is uppercase hexadecimal. Keep leading zeros.
- Use `Device.Wait` for the next readable card. This can include a card already on the reader. Set a context deadline.
- Use `Device.Watch` for continuous monitoring. Keep callbacks short. Cancel the context to stop.
- Use `Event.UIDBytes()` for binary data. Use `Event.ObservedAt` for the local observation time.
- Use `errors.Is` with `Event.Err` or a returned error. Use `errors.As` with `APDUError` to inspect a failed GET DATA status.
- Use keyed fields when constructing events. The new time and error fields are omitted from JSON. The original error text remains in `error`.

### Interpret events

| State | Meaning |
| --- | --- |
| `advertising` | The BLE scan detected a reader. |
| `connected` | The BLE service and notifications are ready. |
| `retrying` | The BLE connection is unavailable. The last card state is uncertain. |
| `present` | Consecutive reads confirmed the UID. The first event can describe a card already present. |
| `empty` | The slot is empty or a different UID replaced the previous one. |
| `read_error` | The card could not be confirmed. Keep the last confirmed state until the next observation. |
| `recovered` | The previous state was confirmed again. An absent UID means the slot is empty. |
| `unavailable` | The slot disappeared. A USB watch can also return a driver error directly. |
| `unresponsive`, `unknown` | PC/SC could not determine a usable card state. |

A card change during an outage can be invisible. Do not use observations as an exactly-once tap counter.

### USB

Use `WaitUSB(ctx, id)` to retry brief contact losses and wait past an unreadable card.
The next UID can belong to a different card. Use `ReadUSBContext` to get the first card error.
For stationary cards use `WatchUSBWithOptions(ctx, id, USBWatchOptions{RemovalDelay: time.Second}, emit)`.
The default removal delay is 40 ms. A longer delay can hide rapid same-card taps.
A persistent read fault still produces a diagnostic.

USB watches stop if the driver reports that the device disappeared, including during a UID read.
List the slots again and verify the physical reader before restarting.
The operating system can assign the same name to another reader. Cancellation requests PC/SC cancellation.
A native driver call can still delay return.

### BLE

Use one session per reader in each process. Concurrent access returns `ErrReaderBusy`.
A one-shot read disconnects after it finishes. Use `WaitBLE` or `WatchBLE` to keep a connection while waiting.
For repeated reads on demand, call `OpenBLE(ctx, id)` once. Call `session.Read(ctx)` for each read.
The context that you pass to `OpenBLE` controls the full session. A transport failure or cancellation during a command ends the session.
Call `session.Close()` when you finish or before you reopen the reader.
A timed-out read can return before the driver finishes. `Close` waits for cleanup.
You can continue after a card error.

RSSI is the last advertisement value. The SDK does not monitor battery charge or change power settings.

Use `WatchBLEWithOptions` to set `PollInterval` and `MaxOfflineBackoff`.
The defaults are two seconds and 30 seconds. Discovery uses an eight-second scan window.
Setup has a 15-second deadline. The command timeout is three seconds including the write.
Native cleanup can add time. On Linux the SDK selects the first powered BlueZ adapter by path.

A GET UID command requires a 24-byte write. The SDK checks the reported capacity before it announces a connection.
If a watch returns `ErrWriteSize`, `ErrPermission` or `ErrUnsupported`, correct the problem before you restart it.
Older BlueZ versions can omit the limit. In that case the SDK relies on the write result and response timeout.
The SDK sends each frame intact. A known card error keeps the session open. A broken frame ends it.
