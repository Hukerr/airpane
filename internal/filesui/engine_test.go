//go:build windows

package filesui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airpane/internal/host"
	"airpane/internal/protocol"
)

func TestDualPaneEngineRecursiveUploadAndDownload(t *testing.T) {
	tmp := t.TempDir()
	remoteRecv := filepath.Join(tmp, "remote_recv")
	localSrc := filepath.Join(tmp, "local_src")
	localDst := filepath.Join(tmp, "local_dst")
	_ = os.MkdirAll(filepath.Join(localSrc, "项目包", "子目录"), 0o755)
	_ = os.MkdirAll(localDst, 0o755)

	f1Data := bytes.Repeat([]byte("AirPane-LAN-2.5G-Stream!"), 2048)
	f2Data := []byte("中文文件内容校验 2026")
	if err := os.WriteFile(filepath.Join(localSrc, "项目包", "big.bin"), f1Data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localSrc, "项目包", "子目录", "说明.txt"), f2Data, 0o644); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(tmp, "host.json")
	cfgStore := host.LoadConfigStore(cfgPath)
	_ = cfgStore.Update(func(c *host.Config) {
		c.Port = 0
		c.DiscoverPort = 0
		c.PIN = "246810"
		c.ReceiveDir = remoteRecv
	})
	srv := host.NewServer(cfgStore)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, err := srv.Start(ctx)
	if err != nil {
		t.Fatalf("host start failed: %v", err)
	}
	defer srv.Stop()

	eng := NewEngine(addr, "246810", nil)
	defer eng.Close()

	// 1. Remote Mkdir
	if err := eng.MkdirRemote(remoteRecv, "目标空间"); err != nil {
		t.Fatalf("MkdirRemote failed: %v", err)
	}
	remoteTarget := filepath.Join(remoteRecv, "目标空间")

	// 2. Recursive folder upload
	eng.EnqueueUploads([]string{filepath.Join(localSrc, "项目包")}, remoteTarget)
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && eng.HasActiveTasks() {
		time.Sleep(50 * time.Millisecond)
	}
	snap := eng.Snapshot()
	if len(snap) != 1 || snap[0].Status != "done" || snap[0].FilesDone != 2 {
		t.Fatalf("upload task unexpected state: %+v", snap)
	}

	got1, err := os.ReadFile(filepath.Join(remoteTarget, "项目包", "big.bin"))
	if err != nil || !bytes.Equal(got1, f1Data) {
		t.Fatalf("uploaded big.bin mismatch: err=%v len=%d", err, len(got1))
	}
	got2, err := os.ReadFile(filepath.Join(remoteTarget, "项目包", "子目录", "说明.txt"))
	if err != nil || !bytes.Equal(got2, f2Data) {
		t.Fatalf("uploaded 说明.txt mismatch: err=%v got=%q", err, string(got2))
	}

	// 3. Recursive folder download back to localDst
	eng.EnqueueDownloads([]RemoteItem{{
		Name:  "项目包",
		Path:  filepath.Join(remoteTarget, "项目包"),
		IsDir: true,
	}}, localDst)
	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && eng.HasActiveTasks() {
		time.Sleep(50 * time.Millisecond)
	}
	snap = eng.Snapshot()
	if len(snap) != 2 || snap[0].Status != "done" || snap[0].FilesDone != 2 {
		t.Fatalf("download task unexpected state: %+v", snap)
	}
	dl1, err := os.ReadFile(filepath.Join(localDst, "项目包", "big.bin"))
	if err != nil || !bytes.Equal(dl1, f1Data) {
		t.Fatalf("downloaded big.bin mismatch: err=%v", err)
	}
	dl2, err := os.ReadFile(filepath.Join(localDst, "项目包", "子目录", "说明.txt"))
	if err != nil || !bytes.Equal(dl2, f2Data) {
		t.Fatalf("downloaded 说明.txt mismatch: err=%v", err)
	}
}

func TestCompletedHistoryCappedNoBloat(t *testing.T) {
	tmp := t.TempDir()
	remoteRecv := filepath.Join(tmp, "recv")
	localSrc := filepath.Join(tmp, "src")
	_ = os.MkdirAll(localSrc, 0o755)

	var paths []string
	for i := 0; i < 75; i++ {
		p := filepath.Join(localSrc, fmt.Sprintf("f_%03d.txt", i))
		if err := os.WriteFile(p, []byte("ok"), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}

	cfgStore := host.LoadConfigStore(filepath.Join(tmp, "host.json"))
	_ = cfgStore.Update(func(c *host.Config) {
		c.Port = 0
		c.DiscoverPort = 0
		c.PIN = "112233"
		c.ReceiveDir = remoteRecv
	})
	srv := host.NewServer(cfgStore)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, err := srv.Start(ctx)
	if err != nil {
		t.Fatalf("host start failed: %v", err)
	}
	defer srv.Stop()

	eng := NewEngine(addr, "112233", nil)
	defer eng.Close()

	eng.EnqueueUploads(paths, remoteRecv)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) && eng.HasActiveTasks() {
		time.Sleep(40 * time.Millisecond)
	}
	snap := eng.Snapshot()
	if len(snap) > maxCompletedHistory {
		t.Fatalf("expected completed task history capped at <= %d, got %d", maxCompletedHistory, len(snap))
	}
	if len(snap) != maxCompletedHistory {
		t.Fatalf("expected %d retained recent completed tasks, got %d", maxCompletedHistory, len(snap))
	}
	qs := eng.QueueSnapshot()
	if qs.CompletedUploads != 75 {
		t.Fatalf("expected monotonic CompletedUploads == 75 even after history cap, got %d", qs.CompletedUploads)
	}
}

func TestDownloadPathTraversalRejected(t *testing.T) {
	// Malicious remote host returning traversal filenames in directory listing
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files/list":
			_ = json.NewEncoder(w).Encode(DirListing{
				Dir: `C:\shared`,
				Entries: []protocol.FileEntry{
					{Name: `..\..\escaped_via_list.txt`, Path: `C:\shared\evil.txt`, IsDir: false, Size: 5},
				},
			})
		case "/api/files/download":
			_, _ = w.Write([]byte("PWNED"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer evilSrv.Close()

	baseTmp := t.TempDir()
	localDst := filepath.Join(baseTmp, "sub", "dst")
	if err := os.MkdirAll(localDst, 0o755); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(strings.TrimPrefix(evilSrv.URL, "http://"), "", nil)
	defer eng.Close()

	// 1. Direct traversal item name
	eng.EnqueueDownloads([]RemoteItem{{Name: `..\..\escaped_direct.txt`, Path: `C:\evil.txt`, IsDir: false, Size: 5}}, localDst)
	// 2. Recursive folder whose remote listing yields traversal entry name
	eng.EnqueueDownloads([]RemoteItem{{Name: "shared", Path: `C:\shared`, IsDir: true}}, localDst)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && eng.HasActiveTasks() {
		time.Sleep(30 * time.Millisecond)
	}

	for _, escaped := range []string{
		filepath.Join(baseTmp, "escaped_direct.txt"),
		filepath.Join(baseTmp, "escaped_via_list.txt"),
		filepath.Join(baseTmp, "sub", "escaped_via_list.txt"),
	} {
		if _, err := os.Stat(escaped); !os.IsNotExist(err) {
			t.Fatalf("CRITICAL: path traversal wrote outside destination: %s", escaped)
		}
	}

	snap := eng.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("expected 2 download tasks, got %d", len(snap))
	}
	for _, task := range snap {
		if task.Status != "error" {
			t.Fatalf("expected traversal task %q to fail with status=error, got %+v", task.Name, task)
		}
	}
}
