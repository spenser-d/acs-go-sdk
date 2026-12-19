package reader

import (
	"context"
	"sync"
)

// Keep each pair of UID samples together. Status monitoring stays independent
// and a slow reader cannot delay operations on another slot.
type slotGate struct {
	token chan struct{}
	users int
}

var usbAccess = struct {
	sync.Mutex
	gates map[string]*slotGate
}{gates: make(map[string]*slotGate)}

func withSlot(ctx context.Context, id string, read func() (string, error)) (string, error) {
	usbAccess.Lock()
	gate := usbAccess.gates[id]
	if gate == nil {
		gate = &slotGate{token: make(chan struct{}, 1)}
		usbAccess.gates[id] = gate
	}
	gate.users++
	usbAccess.Unlock()
	defer func() {
		usbAccess.Lock()
		gate.users--
		if gate.users == 0 {
			delete(usbAccess.gates, id)
		}
		usbAccess.Unlock()
	}()
	select {
	case gate.token <- struct{}{}:
		defer func() { <-gate.token }()
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return read()
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
