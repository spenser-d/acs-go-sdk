// Command aimsstress records anonymized observations from concurrent readers.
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
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spenser-d/acs-go-sdk/pkg/reader"
)

type record struct {
	MS     int64  `json:"ms"`
	Reader string `json:"reader"`
	State  string `json:"state"`
	Tag    int    `json:"tag,omitempty"`
	Error  string `json:"error,omitempty"`
}

type watcher func(context.Context, string, func(reader.Event)) error
type target struct {
	label, id string
	watch     watcher
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("aimsstress", flag.ContinueOnError)
	duration := fs.Duration("duration", 6*time.Minute, "monitoring window")
	id := fs.String("ble", "", "ACR1555 BLE identifier")
	var ids []string
	fs.Func("usb", "exact slot ID, repeat for each USB reader", func(s string) error {
		if strings.TrimSpace(s) == "" {
			return errors.New("missing slot name")
		}
		ids = append(ids, s)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 || *duration <= 0 {
		return errors.New("invalid arguments or duration")
	}
	if len(ids) == 0 {
		if strings.TrimSpace(*id) == "" {
			return errors.New("specify -usb or -ble")
		}
		devices, err := reader.ListUSBContext(ctx)
		if err != nil {
			return err
		}
		for _, d := range devices {
			if strings.Contains(strings.ToUpper(d.ID), "ACR122U") {
				ids = append(ids, d.ID)
			}
		}
		if len(ids) != 2 {
			return errors.New("expected two ACR122U slots, or specify -usb explicitly")
		}
		sort.Strings(ids)
	}
	var targets []target
	seen := map[string]bool{}
	for i, name := range ids {
		if seen[name] {
			return errors.New("duplicate USB slot")
		}
		seen[name] = true
		label := fmt.Sprintf("USB-%d", i+1)
		if i < 26 {
			label = fmt.Sprintf("USB-%c", 'A'+i)
		}
		targets = append(targets, target{label, name, reader.WatchUSB})
	}
	if *id != "" {
		targets = append(targets, target{"BLE", *id, reader.WatchBLE})
	}
	return monitor(ctx, *duration, targets, out)
}

func monitor(parent context.Context, duration time.Duration, targets []target, out io.Writer) error {
	complete := errors.New("monitoring window complete")
	ctx, cancel := context.WithTimeoutCause(parent, duration, complete)
	defer cancel()
	start := time.Now()
	tags := map[string]int{}
	observed := map[string]bool{}
	var mu sync.Mutex
	enc := json.NewEncoder(out)
	var failure error
	log := func(label string, e reader.Event, cause error) {
		mu.Lock()
		defer mu.Unlock()
		if cause != nil && failure == nil {
			failure = fmt.Errorf("%s: %w", label, cause)
			cancel()
		}
		healthy := e.State == reader.StateRecovered ||
			e.State == reader.StateEmpty && e.UID == "" ||
			e.State == reader.StatePresent && e.UID != ""
		observed[label] = healthy && e.Err == nil && e.Error == ""
		if e.UID != "" && tags[e.UID] == 0 {
			tags[e.UID] = len(tags) + 1
		}
		if err := enc.Encode(record{time.Since(start).Milliseconds(), label, e.State, tags[e.UID], e.Error}); err != nil {
			failure = errors.Join(failure, err)
			cancel()
		}
	}
	var wg sync.WaitGroup
	for _, r := range targets {
		wg.Go(func() {
			err := r.watch(ctx, r.id, func(e reader.Event) { log(r.label, e, nil) })
			if ctx.Err() != nil && (err == nil || errors.Is(err, ctx.Err())) {
				return
			}
			if err == nil {
				err = errors.New("watcher stopped early")
			}
			log(r.label, reader.Event{Device: reader.Device{State: "failed"}, Error: err.Error()}, err)
		})
	}
	wg.Wait()
	if failure == nil && context.Cause(ctx) != complete {
		err := ctx.Err()
		if err == nil {
			err = errors.New("monitor stopped before deadline")
		}
		log("all", reader.Event{Device: reader.Device{State: "failed"}, Error: err.Error()}, err)
	}
	if failure == nil {
		for _, r := range targets {
			if !observed[r.label] {
				err := errors.New("no healthy final snapshot")
				log(r.label, reader.Event{Device: reader.Device{State: "failed"}, Error: err.Error()}, err)
			}
		}
	}
	log("all", reader.Event{Device: reader.Device{State: "stopped"}}, nil)
	return failure
}
