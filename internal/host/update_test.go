//go:build windows

package host

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestQuietShiftWorkBarrier(t *testing.T) {
	s := &Server{sessions: map[string]*Session{"live": {}}}
	if s.BeginUpdate() {
		t.Fatal("live media session admitted update")
	}
	delete(s.sessions, "live")
	entered, finish := make(chan struct{}), make(chan struct{})
	handler := s.withNetworkPolicy(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-finish
	})
	request := func() int {
		req := httptest.NewRequest(http.MethodPost, "/api/files/upload", nil)
		req.RemoteAddr = "127.0.0.1:10001"
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec.Code
	}
	done := make(chan int, 1)
	go func() { done <- request() }()
	<-entered
	if s.BeginUpdate() {
		t.Fatal("transfer in progress")
	}
	close(finish)
	if <-done != http.StatusOK || !s.BeginUpdate() {
		t.Fatal("did not release completed transfer")
	}
	if request() != http.StatusServiceUnavailable || s.BeginLoginChange() {
		t.Fatal("new work admitted after freeze")
	}
	s.EndUpdate()
	if !s.BeginUpdate() {
		t.Fatal("admission did not reopen")
	}
	s.EndUpdate()
}
