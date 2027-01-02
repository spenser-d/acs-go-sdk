// Command aimsctl prints JSON Lines. Read, wait and watch include card IDs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spenser-d/acs-go-sdk/pkg/reader"
)

const usage = `Usage:
  aimsctl list                                  List USB slots
  aimsctl scan                                  Scan for Bluetooth readers
  aimsctl read [-timeout 10s] usb|ble ID         Read once
  aimsctl wait [-timeout 30s] usb|ble ID         Wait for a readable card
  aimsctl watch [-removal-delay 1s] usb ID       Monitor a USB slot
  aimsctl watch ble ID                           Monitor a Bluetooth reader

Times above are examples. Omit -timeout for no overall deadline.
Quote IDs containing spaces. Read, wait and watch print card identifiers.`

var errUsage = errors.New("invalid command or arguments")

type operations struct {
	list, scan func(context.Context) ([]reader.Device, error)
	read, wait func(reader.Device, context.Context) (string, error)
	watch      func(context.Context, reader.Device, time.Duration, func(reader.Event)) error
}

func run(ctx context.Context, args []string, out io.Writer) error {
	return execute(ctx, args, out, operations{reader.ListUSBContext, reader.ScanBLE, reader.Device.Read, reader.Device.Wait,
		func(ctx context.Context, d reader.Device, delay time.Duration, emit func(reader.Event)) error {
			if d.Transport == reader.TransportUSB {
				return reader.WatchUSBWithOptions(ctx, d.ID, reader.USBWatchOptions{RemovalDelay: delay}, emit)
			}
			return d.Watch(ctx, emit)
		}})
}

func execute(ctx context.Context, args []string, out io.Writer, ops operations) error {
	enc := json.NewEncoder(out)
	if len(args) == 1 {
		var devices []reader.Device
		var err error
		switch args[0] {
		case "help", "--help", "-h":
			_, err = fmt.Fprintln(out, usage)
			return err
		case "list":
			devices, err = ops.list(ctx)
		case "scan":
			devices, err = ops.scan(ctx)
		default:
			return errUsage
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
	if len(args) == 0 {
		return errUsage
	}
	action := args[0]
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var delay, timeout time.Duration
	switch action {
	case "watch":
		flags.DurationVar(&delay, "removal-delay", 0, "USB removal delay")
	case "read", "wait":
		flags.DurationVar(&timeout, "timeout", 0, "overall deadline")
	default:
		return errUsage
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err = fmt.Fprintln(out, usage)
		}
		return err
	}
	if flags.NArg() != 2 || strings.TrimSpace(flags.Arg(1)) == "" || timeout < 0 || delay < 0 {
		return errUsage
	}
	d := reader.Device{ID: flags.Arg(1)}
	switch flags.Arg(0) {
	case "usb":
		d.Transport = reader.TransportUSB
		d.Name = d.ID
	case "ble":
		if flags.NFlag() > 0 && action == "watch" {
			return errors.New("-removal-delay applies only to USB")
		}
		d.Transport = reader.TransportBLE
		d.ID = strings.TrimSpace(d.ID)
	default:
		return errUsage
	}
	if action != "watch" {
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		op := ops.read
		if action == "wait" {
			op = ops.wait
		}
		value, err := op(d, ctx)
		if err != nil {
			return err
		}
		d.State = reader.StatePresent
		return enc.Encode(reader.Event{Device: d, UID: value})
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var outputErr error
	err := ops.watch(ctx, d, delay, func(e reader.Event) {
		if outputErr == nil {
			outputErr = enc.Encode(e)
			if outputErr != nil {
				cancel()
			}
		}
	})
	if outputErr != nil {
		return outputErr
	}
	return err
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stoppedWatch := ctx.Err() != nil && len(os.Args) > 1 && os.Args[1] == "watch" && errors.Is(err, context.Canceled)
	stop()
	if err != nil && !stoppedWatch {
		if errors.Is(err, errUsage) {
			fmt.Fprintln(os.Stderr, usage)
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}
