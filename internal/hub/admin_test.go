//go:build windows

package hub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"airpane/internal/updater"
)

func TestAdminRestartGuards(t *testing.T) {
	// No sockets or UAC. A custom configuration always denies the last step.
	d := &daemonController{hubToken: "fixture", customConfig: true}
	mux := http.NewServeMux()
	d.registerAPI(mux)
	handler := d.wrapIPC(mux)
	const approve = `{"confirm":true}`
	for _, tt := range []struct {
		method, token, body string
		status              int
	}{
		{"POST", "", approve, 403},
		{"GET", "fixture", approve, 405},
		{"POST", "fixture", "{}", 400},
		{"POST", "fixture", `{"confirm":false}`, 400},
		{"POST", "fixture", approve, 200},
	} {
		req := httptest.NewRequest(tt.method, "/api/hub/host/restart-admin", strings.NewReader(tt.body))
		req.Header.Set("X-AirPane-Hub-Token", tt.token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tt.status || (rec.Code == 200 && !strings.Contains(rec.Body.String(), "自定义配置")) {
			t.Fatalf("%+v: %d %s", tt, rec.Code, rec.Body.String())
		}
	}
	if updater.SameAppProcess(0) || updater.SameAppProcess(-1) {
		t.Fatal("invalid parent accepted")
	}
}
