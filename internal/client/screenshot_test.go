//go:build windows

package client

import (
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

// No listener, WebView or desktop clipboard is used here.
func TestScreenshotHandler(t *testing.T) {
	const host = "127.0.0.1:43120"
	const origin = "http://" + host
	var writes int
	serve := screenshotHandler(host, "window", func(src io.Reader) error {
		writes++
		b, err := io.ReadAll(src)
		if err != nil || string(b) != "png" {
			return errors.New("unexpected image")
		}
		return nil
	})
	for _, tc := range []struct {
		method, from, token, typ, body string
		size                           int64
		status                         int
	}{
		{"POST", origin, "window", "image/png", "png", 3, 204},
		{"GET", origin, "window", "image/png", "png", 3, 403},
		{"POST", origin, "", "image/png", "png", 3, 403},
		{"POST", origin, "other", "image/png", "png", 3, 403},
		{"POST", "http://localhost", "window", "image/png", "png", 3, 403},
		{"POST", origin, "window", "text/plain", "png", 3, 415},
		{"POST", origin, "window", "image/png", "png", 66 << 20, 413},
		{"POST", origin, "window", "image/png", "bad", 3, 400},
	} {
		req := httptest.NewRequest(tc.method, origin+"/api/screenshot", strings.NewReader(tc.body))
		req.Header.Set("Origin", tc.from)
		req.Header.Set("X-AirPane-Screenshot", tc.token)
		req.Header.Set("Content-Type", tc.typ)
		req.ContentLength = tc.size
		w := httptest.NewRecorder()
		serve.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("unexpected response for %+v: %d", tc, w.Code)
		}
	}
	if writes != 2 {
		t.Fatalf("%d calls reached decoder", writes)
	}
}
