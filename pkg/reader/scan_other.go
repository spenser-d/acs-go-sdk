//go:build !darwin

package reader

import (
	"context"
	"time"
	bt "tinygo.org/x/bluetooth"
)

func scan(ctx context.Context, first bool, visit func(bt.Address, string, int16) bool) error {
	matched := make(chan struct{}, 1)
	a := bt.DefaultAdapter
	done := make(chan error, 1)
	go func() {
		done <- a.Scan(func(_ *bt.Adapter, s bt.ScanResult) {
			if visit(s.Address, s.LocalName(), s.RSSI) && first {
				select {
				case matched <- struct{}{}:
				default:
				}
			}
		})
	}()
	var err error
	select {
	case err = <-done:
		return err
	case <-time.After(8 * time.Second):
	case <-ctx.Done():
	case <-matched:
	}
	if stopErr := a.StopScan(); stopErr != nil {
		select {
		case err = <-done:
		case <-time.After(time.Second):
			return stopErr
		}
	} else {
		err = <-done
	}
	return err
}
