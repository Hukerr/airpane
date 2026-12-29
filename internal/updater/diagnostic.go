//go:build windows

package updater

import (
	"airpane/internal/protocol"
	"airpane/internal/winapi"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// RC3 local-only diagnostics. Never log errors, paths, URLs, device state,
// arbitrary process output, clipboard data or the handoff payload.
type diagnostic struct {
	At      time.Time `json:"at"`
	Where   string    `json:"where"`
	From    string    `json:"from"`
	To      string    `json:"to,omitempty"`
	Code    string    `json:"code"`
	HTTP    int       `json:"http,omitempty"`
	Outcome string    `json:"outcome"`
}

var diagMu sync.Mutex

func recordDiagnostic(where, to, code string, status int, outcome string) {
	diagMu.Lock()
	defer diagMu.Unlock()
	_ = winapi.AsOrdinary(func() error {
		base, err := os.UserCacheDir()
		if err != nil {
			return err
		}
		dir := filepath.Join(base, "AirPane", "QuietShift", "diagnostics")
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		d := diagnostic{time.Now().UTC(), where, protocol.Version, to, code, status, outcome}
		files, _ := os.ReadDir(dir)
		var names []string
		for _, f := range files {
			if f.Type().IsRegular() && strings.HasPrefix(f.Name(), "qs-") && strings.HasSuffix(f.Name(), ".json") {
				names = append(names, f.Name())
			}
		}
		sort.Sort(sort.Reverse(sort.StringSlice(names)))
		if len(names) > 0 {
			b, _ := readSmall(filepath.Join(dir, names[0]), 2048)
			var prev diagnostic
			if json.Unmarshal(b, &prev) == nil && d.At.Sub(prev.At) < time.Minute {
				prev.At = d.At
				if prev == d {
					return nil
				}
			}
		}
		raw, _ := json.Marshal(d)
		if err := commitFile(filepath.Join(dir, fmt.Sprintf("qs-%019d.json", d.At.UnixNano())), raw); err != nil {
			return err
		}
		for i := 59; i < len(names); i++ {
			_ = os.Remove(filepath.Join(dir, names[i]))
		}
		return nil
	})
}
