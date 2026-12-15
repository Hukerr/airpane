//go:build windows

package client

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSessionProxy(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-AirPane-Session") != "window" || r.Header.Get("X-AirPane-Hub-Token") != "local-token" {
			t.Error("missing session credentials")
		}
		w.Header().Set("X-Received-Path", r.URL.Path)
	}))
	defer hub.Close()
	ui := http.NewServeMux()
	const host = "127.0.0.1:12345"
	opts := LaunchOptions{SessionID: "window", DaemonAPIBase: hub.URL, DaemonToken: "local-token"}
	if err := registerSessionProxy(ui, host, opts); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"resolve", "status"} {
		req := httptest.NewRequest("POST", "http://"+host+"/api/session/"+action, strings.NewReader("{}"))
		req.Header.Set("Origin", "http://"+host)
		rec := httptest.NewRecorder()
		ui.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Received-Path") != "/api/hub/session/"+action {
			t.Fatalf("failed to forward %s: %d %v", action, rec.Code, rec.Header())
		}
	}
}
