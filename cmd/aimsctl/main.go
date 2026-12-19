// Command aimsctl prints JSON Lines. Only read and watch request card IDs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/spenser-d/acs-go-sdk/pkg/reader"
	"io"
	"os"
	"os/signal"
)

const usage = `Usage:
  aimsctl list                 List USB / PC/SC slots
  aimsctl scan                 Scan for ACR1555 Bluetooth readers
  aimsctl read usb|ble ID      Read a UID once
  aimsctl watch usb|ble ID     Stream changes until Ctrl+C

Use the exact id from list or scan. Quote names containing spaces.
Output is JSON Lines. Read and watch include card identifiers.`

func run(ctx context.Context, args []string, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	enc := json.NewEncoder(out)
	if len(args) == 1 {
		var devices []reader.Device
		var err error
		switch args[0] {
		case "help", "--help", "-h":
			_, err = fmt.Fprintln(out, usage)
			return err
		case "list":
			devices, err = reader.ListUSB()
		case "scan":
			devices, err = reader.ScanBLE(ctx)
		default:
			return errors.New(usage)
		}
		if err != nil {
			return err
		}
		for _, d := range devices {
			if err = enc.Encode(d); err != nil {
				return err
			}
		}
		return nil
	}
	if len(args) != 3 || (args[1] != "usb" && args[1] != "ble") || args[2] == "" {
		return errors.New(usage)
	}
	id := args[2]
	switch args[0] {
	case "read":
		var value string
		var err error
		transport := "pcsc"
		if args[1] == "usb" {
			value, err = reader.ReadUSBContext(ctx, id)
		} else {
			transport = "ble"
			value, err = reader.ReadBLE(ctx, id)
		}
		if err != nil {
			return err
		}
		return enc.Encode(reader.Event{Device: reader.Device{ID: id, Transport: transport, State: "present"}, UID: value})
	case "watch":
		var outputErr error
		emit := func(e reader.Event) {
			if outputErr == nil {
				outputErr = enc.Encode(e)
				if outputErr != nil {
					cancel()
				}
			}
		}
		watch := reader.WatchUSB
		if args[1] == "ble" {
			watch = reader.WatchBLE
		}
		err := watch(ctx, id, emit)
		if outputErr != nil {
			return outputErr
		}
		return err
	}
	return errors.New(usage)
}
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
