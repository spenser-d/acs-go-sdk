package reader

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/tinygo-org/cbgo"
	bt "tinygo.org/x/bluetooth"
)

// TinyGo Bluetooth v0.17's Darwin Scan and StopScan share an unsynchronized
// channel. Use its underlying CoreBluetooth binding directly for discovery.
// The caller owns the scan lock; callbacks never start or stop a scan.
type scanDelegate struct {
	cbgo.CentralManagerDelegateBase
	mu       sync.Mutex
	onResult func(bt.Address, string, int16)
}

func (d *scanDelegate) DidDiscoverPeripheral(_ cbgo.CentralManager, p cbgo.Peripheral, adv cbgo.AdvFields, rssi int) {
	if adv.LocalName == "" {
		return
	}
	uuid, err := bt.ParseUUID(p.Identifier().String())
	if err != nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.onResult != nil {
		d.onResult(bt.Address{UUID: uuid}, adv.LocalName, int16(rssi))
	}
}

var macScanner = sync.OnceValues(func() (cbgo.CentralManager, *scanDelegate) {
	central := cbgo.NewCentralManager(nil)
	delegate := &scanDelegate{}
	central.SetDelegate(delegate)
	return central, delegate
})

func scan(ctx context.Context, first bool, visit func(bt.Address, string, int16) bool) error {
	cm, d := macScanner()
	ready, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for cm.State() != cbgo.ManagerStatePoweredOn {
		select {
		case <-ready.Done():
			return fmt.Errorf("Bluetooth unavailable: %w", ready.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
	matched := make(chan struct{}, 1)
	d.mu.Lock()
	d.onResult = func(a bt.Address, n string, r int16) {
		if visit(a, n, r) && first {
			select {
			case matched <- struct{}{}:
			default:
			}
		}
	}
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.onResult = nil; d.mu.Unlock() }()
	cm.Scan(nil, nil)
	defer cm.StopScan()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-matched:
	case <-time.After(8 * time.Second):
	}
	return nil
}
