//go:build windows

package transfer

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSanitizeFilenameHardening(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"normal.txt", "normal.txt"},
		{`..\..\evil.exe`, "evil.exe"},
		{"CON", "_CON"},
		{"nul.txt", "_nul.txt"},
		{"COM1.log", "_COM1.log"},
		{"LPT9", "_LPT9"},
		{"bad:name*with?chars<>|.txt", "bad_name_with_chars___.txt"},
		{"trailing...   ", "trailing"},
		{"...", "file.bin"},
		{"", "file.bin"},
	}
	for _, tc := range cases {
		if got := SanitizeFilename(tc.in); got != tc.want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	longName := strings.Repeat("a", 300) + ".txt"
	gotLong := SanitizeFilename(longName)
	if len([]rune(gotLong)) > 215 || !strings.HasSuffix(gotLong, ".txt") {
		t.Fatalf("long filename not capped properly: len=%d got=%q", len([]rune(gotLong)), gotLong)
	}
}

func TestHandleUploadConcurrentAtomicAndRejectsVirtualRoot(t *testing.T) {
	recv := t.TempDir()
	mgr := NewManager(recv)

	// 1. Virtual root upload must be rejected (400)
	reqVirt := httptest.NewRequest(http.MethodPost, "/api/files/upload?dir=__drives__&name=test.txt", strings.NewReader("x"))
	recVirt := httptest.NewRecorder()
	mgr.HandleUpload(recVirt, reqVirt)
	if recVirt.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on virtual root upload, got %d", recVirt.Code)
	}

	// 2. Traversal rel must be rejected (400)
	reqTrav := httptest.NewRequest(http.MethodPost, "/api/files/upload?rel="+url.QueryEscape(`..\..\outside`)+"&name=test.txt", strings.NewReader("x"))
	recTrav := httptest.NewRecorder()
	mgr.HandleUpload(recTrav, reqTrav)
	if recTrav.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on rel traversal, got %d", recTrav.Code)
	}

	// 3. Parallel same-filename uploads must atomically reserve distinct names without corruption
	const workers = 8
	var wg sync.WaitGroup
	paths := make([]string, workers)
	errs := make([]int, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := bytes.Repeat([]byte{byte('A' + idx)}, 4096)
			req := httptest.NewRequest(http.MethodPost, "/api/files/upload?name=dup.bin", bytes.NewReader(body))
			rec := httptest.NewRecorder()
			mgr.HandleUpload(rec, req)
			errs[idx] = rec.Code
			if rec.Code == http.StatusOK {
				var res struct {
					SavedPath string `json:"saved_path"`
				}
				_ = json.Unmarshal(rec.Body.Bytes(), &res)
				paths[idx] = res.SavedPath
			}
		}(i)
	}
	wg.Wait()

	seen := make(map[string]bool)
	for i := 0; i < workers; i++ {
		if errs[i] != http.StatusOK || paths[i] == "" {
			t.Fatalf("worker %d failed: code=%d path=%q", i, errs[i], paths[i])
		}
		if seen[paths[i]] {
			t.Fatalf("duplicate reserved path %q across concurrent uploads!", paths[i])
		}
		seen[paths[i]] = true
		data, err := os.ReadFile(paths[i])
		if err != nil || !bytes.Equal(data, bytes.Repeat([]byte{byte('A' + i)}, 4096)) {
			t.Fatalf("worker %d payload corrupted at %q: err=%v len=%d", i, paths[i], err, len(data))
		}
	}
}

func TestHandleMkdirAndOpenFolderHardening(t *testing.T) {
	recv := t.TempDir()
	mgr := NewManager(recv)

	// Mkdir succeeds once, then returns 409 Conflict on duplicate
	mk1 := httptest.NewRequest(http.MethodPost, "/api/files/mkdir", strings.NewReader(`{"dir":`+jsonQuote(recv)+`,"name":"NewSub"}`))
	rec1 := httptest.NewRecorder()
	mgr.HandleMkdir(rec1, mk1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first HandleMkdir expected 200, got %d (%s)", rec1.Code, rec1.Body.String())
	}

	mk2 := httptest.NewRequest(http.MethodPost, "/api/files/mkdir", strings.NewReader(`{"dir":`+jsonQuote(recv)+`,"name":"NewSub"}`))
	rec2 := httptest.NewRecorder()
	mgr.HandleMkdir(rec2, mk2)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("duplicate HandleMkdir expected 409, got %d (%s)", rec2.Code, rec2.Body.String())
	}

	// HandleOpenFolder must reject files (.exe), non-existent paths, virtual roots, and non-POST
	fakeExe := filepath.Join(recv, "calc.exe")
	_ = os.WriteFile(fakeExe, []byte("MZ"), 0o644)

	for _, tc := range []struct {
		method string
		target string
		want   int
	}{
		{http.MethodGet, "/api/files/open?dir=" + url.QueryEscape(recv), http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/files/open?dir=__drives__", http.StatusBadRequest},
		{http.MethodPost, "/api/files/open?dir=" + url.QueryEscape(fakeExe), http.StatusBadRequest},
		{http.MethodPost, "/api/files/open?dir=" + url.QueryEscape(filepath.Join(recv, "does-not-exist")), http.StatusBadRequest},
	} {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		rec := httptest.NewRecorder()
		mgr.HandleOpenFolder(rec, req)
		if rec.Code != tc.want {
			t.Errorf("HandleOpenFolder %s %s = %d, want %d (body=%q)", tc.method, tc.target, rec.Code, tc.want, rec.Body.String())
		}
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
