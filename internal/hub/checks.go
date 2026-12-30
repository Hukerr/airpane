//go:build windows

package hub

import (
	"encoding/json"
	"io"
	"net/http"
)

// The authenticated dashboard may choose a preset. The update trust root,
// SDK policy and any custom interval already stored remain outside this API.
func (d *daemonController) saveCheckInterval(w http.ResponseWriter, r *http.Request) {
	fail := func(msg string) { writeJSON(w, map[string]any{"ok": false, "error": msg}) }
	if d.customConfig {
		fail("指定端口或配置文件的实例不执行应用升级")
		return
	}
	var req struct {
		Choice string `json:"choice"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		fail("请选择有效的检查间隔")
		return
	}
	switch req.Choice {
	case "default", "1m", "5m", "15m", "30m", "1h", "6h", "24h", "off":
	default:
		fail("请选择有效的检查间隔")
		return
	}
	if err := d.upd.SetCheckInterval(r.Context(), req.Choice); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "checks": d.upd.Checks()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "checks": d.upd.Checks()})
}
