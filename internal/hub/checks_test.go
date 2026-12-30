//go:build windows

package hub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"airpane/internal/updater"
)

func TestQuietShiftIntervalIPC(t *testing.T) {
	d := &daemonController{hubToken: "fixture", upd: updater.NewManager()}
	mux := http.NewServeMux()
	d.registerAPI(mux)
	handler := d.wrapIPC(mux)
	for _, tc := range []struct {
		method, token, body string
		status              int
		match               string
	}{
		{"POST", "", "{}", 403, "unauthorized"},
		{"GET", "fixture", "{}", 405, "method"},
		{"POST", "fixture", `{"choice":"1m","sdk":"off"}`, 200, "有效"},
		{"POST", "fixture", `{"choice":"off"}{}`, 200, "有效"},
		{"POST", "fixture", `{"choice":"1s"}`, 200, "有效"},
		{"POST", "fixture", `{"choice":"1m"}`, 200, "尚不可用"},
		{"POST", "fixture", `{"choice":"off"}`, 200, "尚不可用"},
		{"POST", "fixture", `{"choice":"default"}`, 200, "尚不可用"},
	} {
		req := httptest.NewRequest(tc.method, "/api/hub/update/interval", strings.NewReader(tc.body))
		req.Header.Set("X-AirPane-Hub-Token", tc.token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.match) {
			t.Fatalf("%+v: %d %s", tc, rec.Code, rec.Body.String())
		}
	}
}
