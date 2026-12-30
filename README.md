# ACS Go SDK

Read the unique identifier (UID) of an NFC card. Monitor card insertion and removal.

| Reader | USB (PC/SC) | Bluetooth Low Energy (BLE) |
| --- | --- | --- |
| ACS ACR122U | Yes | No |
| ACS ACR1555U-A1 | Yes | Yes |

The new drivers need hardware tests on macOS, Windows and Linux.

## Prepare the reader

1. Install Go 1.25 or later.
2. On macOS, install the Xcode Command Line Tools. Enable CGO.
3. On Linux, enable CGO. Install a C compiler, pkg-config, PC/SC development files and BlueZ.
4. On Windows, you can build with CGO disabled.
5. For USB, install the PC/SC driver. On Linux, start the PC/SC service.
6. For BLE, select NFC reader mode. Disconnect the USB cable. Make sure that the blue light flashes.

## Read a card

1. Install the SDK and CLI in your Go module.

   ```sh
   go get github.com/spenser-d/acs-go-sdk/pkg/reader@main
   go install github.com/spenser-d/acs-go-sdk/cmd/aimsctl@main
   ```

2. Run `aimsctl list` for USB or `aimsctl scan` for BLE.
3. Copy the `id` of the contactless reader.
4. Save this example as `main.go`. Replace `READER_ID` with the copied value.

   ```go
   package main

   import (
       "context"
       "fmt"
       "log"
       "time"

       "github.com/spenser-d/acs-go-sdk/pkg/reader"
   )

   func main() {
       ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
       defer cancel()
       d := reader.Device{Transport: reader.TransportUSB, ID: "READER_ID"}
       uid, err := d.Wait(ctx)
       if err != nil {
           log.Fatal(err)
       }
       fmt.Println(uid)
   }
   ```

5. For BLE, use `reader.TransportBLE`.
6. Run `go run main.go`. Put a card on the reader.

## Monitor a reader

Use `d.Watch(ctx, emit)`. Count only `present` events with a UID.
A `recovered` event does not indicate a new card insertion.

[Events, recovery and CLI commands](docs/operation.md) · [Hardware tests](docs/verification.md) · [License](LICENSE) · [Dependencies](THIRD_PARTY_NOTICES.txt)
