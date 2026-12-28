//go:build windows

package hub

import (
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
)

func TestDaemonSignal(t *testing.T) {
	var calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("X-AirPane-Hub-Token") != "test-token" {
			t.Error("missing authentication")
		}
		switch r.URL.Path {
		case "/api/hub/wake", "/api/hub/quit":
			calls.Add(1)
		default:
			t.Error("unexpected request")
		}
	}))
	defer target.Close()
	i := daemonIPCInfo{URL: target.URL, Token: "test-token", PID: os.Getpid()}
	if !sendDaemonSignal(i, "wake", 0) || !sendDaemonSignal(i, "quit", i.PID) {
		t.Fatal("expected authenticated signal")
	}
	if sendDaemonSignal(i, "quit", i.PID+1) || sendDaemonSignal(i, "quit", 0) || sendDaemonSignal(i, "anything", i.PID) {
		t.Fatal("invalid signal")
	}
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/hub/quit", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	for _, addr := range []string{redirect.URL, target.URL + "/path", "http://192.168.1.2:9477", "http://someone@127.0.0.1:9477", "http://127.0.0.1:9477?url=x"} {
		bad := i
		bad.URL = addr
		if sendDaemonSignal(bad, "wake", 0) {
			t.Error("followed untrusted route", addr)
		}
	}
	i.Token = ""
	if sendDaemonSignal(i, "wake", 0) || calls.Load() != 2 {
		t.Fatal("unauthenticated signal or redirect")
	}
}
