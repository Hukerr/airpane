//go:build windows

package updater

import (
	"context"
	"testing"
)

func TestQuietShiftSDKLinkQueue(t *testing.T) {
	q := &linkQueue{changes: make(chan bool, 2), ready: make(chan struct{})}
	if !activeLink.CompareAndSwap(nil, q) {
		t.Fatal("another subscription")
	}
	defer activeLink.Store(nil)
	for _, v := range []uint32{0, 5, 1, 2, 3, 3, 1, 2, 4, 3, 3} {
		connectivityChanged(0, &v)
	}
	select {
	case <-q.ready:
	default:
		t.Fatal("no initial state")
	}
	if len(q.changes) != 2 || <-q.changes || !<-q.changes {
		t.Fatal("last reconnect lost")
	}
	connectivityChanged(0, nil)
	for _, v := range []uint32{3, 0, 5, 3} {
		connectivityChanged(0, &v)
	}
	if len(q.changes) != 0 {
		t.Fatal("duplicated unchanged link")
	}
}

func TestQuietShiftSDKWindowsHint(t *testing.T) {
	// Observe the current OS hint without changing connectivity or using a socket.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q := &linkQueue{changes: make(chan bool, 2), ready: make(chan struct{})}
	stop := subscribeHints(ctx, q)
	if stop == nil {
		if activeLink.Load() != nil {
			t.Fatal("failed subscription leaked")
		}
		t.Skip("Windows connectivity hints unavailable, address fallback applies")
	}
	stop()
	if activeLink.Load() != nil || len(q.changes) == 0 {
		t.Fatal("missing initial callback or leaked subscription")
	}
	t.Log("Windows initial network hint, online:", <-q.changes)
}
