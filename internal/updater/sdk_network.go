//go:build windows

package updater

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Only the tray daemon runs the updater. Each invocation has its own queue.
// Never block a system callback on a Node child, or retain a Go pointer in Windows.
type linkQueue struct {
	mu            sync.Mutex
	known, online bool
	changes       chan bool
	ready         chan struct{}
}

func (q *linkQueue) set(online bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.known && q.online == online {
		return
	}
	q.online = online
	// Changes alternate, so the last two suffice even during a long refresh.
	select {
	case q.changes <- online:
	default:
		select {
		case <-q.changes:
		default:
		}
		q.changes <- online
	}
	if !q.known {
		q.known = true
		close(q.ready)
	}
}

var (
	activeLink   atomic.Pointer[linkQueue]
	notifyHint   = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("NotifyNetworkConnectivityHintChange")
	hintCallback = sync.OnceValue(func() uintptr { return windows.NewCallback(connectivityChanged) })
)

// The Windows x64 ABI passes NL_NETWORK_CONNECTIVITY_HINT (12 bytes) by
// reference. Only the first DWORD (NL_NETWORK_CONNECTIVITY_LEVEL_HINT) matters.
func connectivityChanged(_ uintptr, level *uint32) uintptr {
	if q := activeLink.Load(); q != nil && level != nil {
		switch *level {
		case 1, 2, 4: // none, local only, or captive portal
			q.set(false)
		case 3: // Internet
			q.set(true)
		}
	}
	return 0
}

func subscribeHints(ctx context.Context, q *linkQueue) func() {
	if runtime.GOARCH != "amd64" || notifyHint.Find() != nil || !activeLink.CompareAndSwap(nil, q) {
		return nil
	}
	var handle windows.Handle
	result, _, _ := notifyHint.Call(hintCallback(), 0, 1, uintptr(unsafe.Pointer(&handle)))
	if result != 0 {
		activeLink.Store(nil)
		return nil
	}
	stop := func() {
		windows.CancelMibChangeNotify2(handle)
		activeLink.Store(nil)
	}
	// Queue the initial connectivity state before WatchSDK's startup check.
	select {
	case <-q.ready:
		return stop
	case <-ctx.Done():
	case <-time.After(time.Second):
	}
	stop()
	return nil
}

func sdkNetwork(ctx context.Context) (<-chan bool, func()) {
	q := &linkQueue{changes: make(chan bool, 2), ready: make(chan struct{})}
	if stop := subscribeHints(ctx, q); stop != nil {
		return q.changes, stop
	}
	// Older Windows or unavailable network status service. Follow local
	// addresses, without contacting a probe service or reading user settings.
	ctx, cancel := context.WithCancel(ctx)
	sample := func() {
		if addrs, err := linkAddresses(); err == nil {
			q.set(addrs != "")
		}
	}
	sample()
	go func() {
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				sample()
			}
		}
	}()
	return q.changes, cancel
}
