// Command aimsstress monitors exactly two ACR122Us and one ACR1555 concurrently.
// Card numbers are assigned in memory for this run only.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/spenser-d/acs-go-sdk/pkg/reader"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"time"
)

type record struct {
	MS     int64  `json:"ms"`
	Reader string `json:"reader"`
	State  string `json:"state"`
	Tag    int    `json:"tag,omitempty"`
	Error  string `json:"error,omitempty"`
}

func main() {
	duration := flag.Duration("duration", 6*time.Minute, "monitoring window")
	id := flag.String("ble", "", "ACR1555 BLE identifier")
	flag.Parse()
	if *id == "" || *duration <= 0 {
		flag.Usage()
		os.Exit(2)
	}
	devices, err := reader.ListUSB()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var names []string
	for _, d := range devices {
		if strings.Contains(strings.ToUpper(d.ID), "ACR122U") {
			names = append(names, d.ID)
		}
	}
	if len(names) != 2 {
		fmt.Fprintln(os.Stderr, "expected two ACR122U slots")
		os.Exit(1)
	}
	sort.Strings(names)
	base, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(base, *duration)
	defer cancel()
	start := time.Now()
	tags := map[string]int{}
	var mu sync.Mutex
	out := json.NewEncoder(os.Stdout)
	log := func(label string, e reader.Event) {
		mu.Lock()
		defer mu.Unlock()
		if e.UID != "" && tags[e.UID] == 0 {
			tags[e.UID] = len(tags) + 1
		}
		if err := out.Encode(record{time.Since(start).Milliseconds(), label, e.State, tags[e.UID], e.Error}); err != nil {
			cancel()
		}
	}
	var wg sync.WaitGroup
	for i, name := range append(names, *id) {
		label := []string{"USB-A", "USB-B", "BLE"}[i]
		watch := reader.WatchUSB
		if i == 2 {
			watch = reader.WatchBLE
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := watch(ctx, name, func(e reader.Event) { log(label, e) })
			if err != nil && ctx.Err() == nil {
				log(label, reader.Event{Device: reader.Device{State: "failed"}, Error: err.Error()})
				cancel()
			}
		}()
	}
	wg.Wait()
	log("all", reader.Event{Device: reader.Device{State: "stopped"}})
}
