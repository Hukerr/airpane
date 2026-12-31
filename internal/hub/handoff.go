//go:build windows

package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"airpane/internal/updater"
)

// One lifecycle per daemon. The caller supervises only after all the old
// network handles, WebView children and the single-instance lock are gone.
type Lifecycle struct {
	Incoming *updater.Trial
	Next     *updater.Activation
}

type updateGate struct {
	sync.RWMutex
	exit      sync.Mutex
	life      *Lifecycle
	testing   atomic.Bool
	lastPulse atomic.Int64
	restored  atomic.Bool
}

func (d *daemonController) restoreState() *updater.DashboardState {
	gate := &d.updateGate
	if gate.life != nil && gate.life.Incoming != nil && !gate.life.Incoming.Dashboard.Tray && !gate.restored.Load() {
		return &gate.life.Incoming.Dashboard
	}
	return nil
}

func (d *daemonController) readyPulse(w http.ResponseWriter, r *http.Request) {
	d.updateGate.restored.Store(true)
	d.updateGate.lastPulse.Store(time.Now().UnixMilli())
	writeJSON(w, map[string]any{"ok": true, "testing": d.updateGate.testing.Load()})
}

func (d *daemonController) confirmTrial(t *updater.Trial, servicesAlive func() bool) error {
	healthy := func() bool {
		select {
		case <-d.quitCh:
			return false
		default:
		}
		if !servicesAlive() {
			return false
		}
		if t.Dashboard.Tray {
			return true
		}
		d.hubMu.Lock()
		open := d.hubPID > 0
		d.hubMu.Unlock()
		return open && time.Now().UnixMilli()-d.updateGate.lastPulse.Load() < 6000
	}
	limit := time.After(25 * time.Second)
	for !healthy() {
		select {
		case <-d.quitCh:
			return errors.New("trial stopped")
		case <-limit:
			return errors.New("dashboard did not initialize")
		case <-time.After(100 * time.Millisecond):
		}
	}
	return t.Confirm(healthy)
}

func (d *daemonController) idleDashboard(w http.ResponseWriter, r *http.Request) {
	var state updater.DashboardState
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&state) != nil || state.Tray || !state.Valid() {
		http.Error(w, "invalid dashboard state", http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]bool{"ok": d.trySwitch(state)})
}

// Called while launchMu is held so a new session cannot race maintenance.
func (d *daemonController) hasOutgoingWork() bool {
	d.sessMu.Lock()
	defer d.sessMu.Unlock()
	return len(d.outgoing) > 0 || len(d.sessCmds) > 0 || len(d.filesProcs) > 0
}

// Only try a silent handoff from the tray if no dashboard is open.
func (d *daemonController) trySwitch(state updater.DashboardState) bool {
	g := &d.updateGate
	if g.life == nil || g.testing.Load() || (d.upd.Ready() == nil && !d.upd.StandbyAutomatic()) || !g.TryLock() {
		return false
	}
	switched := false
	defer func() {
		if !switched {
			g.Unlock()
		}
	}()
	g.exit.Lock()
	defer g.exit.Unlock()
	select {
	case <-d.quitCh:
		return false
	default:
	}
	if !d.hubLaunchMu.TryLock() {
		return false
	}
	defer d.hubLaunchMu.Unlock()
	d.hubMu.Lock()
	hasWindow := d.hubPID != 0
	d.hubMu.Unlock()
	if state.Tray == hasWindow || !d.launchMu.TryLock() {
		return false
	}
	defer d.launchMu.Unlock()
	if d.hasOutgoingWork() || !d.srv.BeginUpdate() {
		return false
	}
	if d.upd.Ready() == nil {
		defer d.srv.EndUpdate()
		_ = d.upd.UpdateStandby(false)
		return false
	}
	activation, err := d.upd.Activate(state)
	if err != nil {
		d.srv.EndUpdate()
		return false
	}
	switched = true
	g.life.Next = activation
	d.quitOnce.Do(func() { close(d.quitCh) })
	return true
}

func (d *daemonController) watchStaged() {
	for {
		select {
		case <-d.quitCh:
			return
		case <-d.upd.Staged():
		}
		for d.upd.Ready() != nil || d.upd.StandbyAutomatic() {
			if d.trySwitch(updater.DashboardState{Tray: true}) {
				return
			}
			select {
			case <-d.quitCh:
				return
			case <-time.After(4 * time.Second):
			}
		}
	}
}
