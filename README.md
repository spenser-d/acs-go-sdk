# ACS Go SDK

Use this Go package to read the unique identifier (UID) of an NFC card.
You can also monitor card insertion and removal.

| Reader | USB (PC/SC) | Bluetooth Low Energy (BLE) |
| --- | --- | --- |
| ACS ACR122U | Yes | No |
| ACS ACR1555U-A1 | Yes | Yes |

We tested the readers on macOS. We compiled the SDK for Windows and Linux without hardware tests.

## Prepare the reader

1. Install Go 1.25 or later.
2. On macOS, install the Xcode Command Line Tools.
3. On Linux, install a C compiler, pkg-config, PC/SC development files and BlueZ.
4. For USB, install the PC/SC driver. On Linux, start the PC/SC service.
5. For BLE, set the ACR1555U-A1 to NFC reader mode. Disconnect the USB cable. Make sure that the blue light flashes.

## Read a card

1. Run these commands in your Go module.

   ```sh
   go get github.com/spenser-d/acs-go-sdk/pkg/reader@main
   go install github.com/spenser-d/acs-go-sdk/cmd/aimsctl@main
   ```

2. Use `aimsctl list` for USB or `aimsctl scan` for BLE.
3. Copy the `id` of the contactless reader.
4. Put a card on the reader.
5. Save this example as `main.go`. Replace `READER_ID` with the copied value.

   ```go
   package main

   import (
       "fmt"
       "log"

       "github.com/spenser-d/acs-go-sdk/pkg/reader"
   )

   func main() {
       uid, err := reader.ReadUSB("READER_ID")
       if err != nil {
           log.Fatal(err)
       }
       fmt.Println(uid)
   }
   ```

6. For BLE, import `context`. Use `reader.ReadBLE(context.Background(), "READER_ID")` in place of `reader.ReadUSB("READER_ID")`.
7. Run `go run main.go` to show the UID.

## Monitor a reader

Use `reader.WatchUSB` or `reader.WatchBLE`. Count only `present` events with a UID.
A `recovered` event does not indicate a new card insertion.
Use only one BLE session per reader in each process.

## Handle short USB signal losses

Use `reader.WaitUSB(ctx, id)` to get the next confirmed UID. Set a deadline for `ctx`.
The next UID can come from a different card.

For stationary cards, use `reader.WatchUSBWithOptions(ctx, id, reader.USBWatchOptions{RemovalDelay: time.Second}, emit)`.
This delay can hide quick taps of the same card. For quick taps, keep the default 40 ms delay.

[Apache License 2.0](LICENSE)
