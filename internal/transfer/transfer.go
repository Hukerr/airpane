package transfer

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"airpane/internal/protocol"
)

// Manager handles high-speed LAN file upload/download between client and host.
type Manager struct {
	mu         sync.RWMutex
	receiveDir string
}

func NewManager(receiveDir string) *Manager {
	if receiveDir == "" {
		home, _ := os.UserHomeDir()
		receiveDir = filepath.Join(home, "Desktop", "AirPane_Received")
	}
	_ = os.MkdirAll(receiveDir, 0o755)
	return &Manager{receiveDir: receiveDir}
}

func (m *Manager) GetReceiveDir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.receiveDir
}

func (m *Manager) SetReceiveDir(dir string) {
	if dir == "" {
		return
	}
	_ = os.MkdirAll(dir, 0o755)
	m.mu.Lock()
	m.receiveDir = dir
	m.mu.Unlock()
}

func uniquePath(dir, filename string) string {
	base := filepath.Base(filename)
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		base = "file.bin"
	}
	target := filepath.Join(dir, base)
	if _, err := os.Stat(target); os.IsNotExist(err) {
		return target
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; i < 10000; i++ {
		cand := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return target
}

// HandleUpload streams an uploaded file straight to disk without buffering the whole file in RAM.
func (m *Manager) HandleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	recvDir := m.GetReceiveDir()
	_ = os.MkdirAll(recvDir, 0o755)

	// Support raw body streaming (X-Filename header or ?name=) for ultra-fast big file transfers,
	// as well as standard multipart/form-data.
	filename := r.URL.Query().Get("name")
	if filename == "" {
		filename = r.Header.Get("X-Filename")
	}

	var savedName string
	var savedPath string
	var written int64

	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "invalid multipart: "+err.Error(), http.StatusBadRequest)
			return
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, "read part error: "+err.Error(), http.StatusInternalServerError)
				return
			}
			fn := part.FileName()
			if fn == "" {
				_ = part.Close()
				continue
			}
			dstPath := uniquePath(recvDir, fn)
			f, err := os.Create(dstPath)
			if err != nil {
				_ = part.Close()
				http.Error(w, "create file error: "+err.Error(), http.StatusInternalServerError)
				return
			}
			n, copyErr := io.CopyBuffer(f, part, make([]byte, 512*1024))
			_ = f.Close()
			_ = part.Close()
			if copyErr != nil {
				_ = os.Remove(dstPath)
				http.Error(w, "write file error: "+copyErr.Error(), http.StatusInternalServerError)
				return
			}
			savedPath = dstPath
			savedName = filepath.Base(dstPath)
			written += n
		}
	} else {
		if filename == "" {
			filename = "upload.bin"
		}
		dstPath := uniquePath(recvDir, filename)
		f, err := os.Create(dstPath)
		if err != nil {
			http.Error(w, "create file error: "+err.Error(), http.StatusInternalServerError)
			return
		}
		n, copyErr := io.CopyBuffer(f, r.Body, make([]byte, 512*1024))
		_ = f.Close()
		if copyErr != nil {
			_ = os.Remove(dstPath)
			http.Error(w, "write file error: "+copyErr.Error(), http.StatusInternalServerError)
			return
		}
		savedPath = dstPath
		savedName = filepath.Base(dstPath)
		written = n
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":         true,
		"name":       savedName,
		"saved_path": savedPath,
		"size":       written,
	})
}

// HandleList lists files in a host directory (defaults to ReceiveDir; supports quick shortcuts & drive roots).
func (m *Manager) HandleList(w http.ResponseWriter, r *http.Request) {
	dir := r.URL.Query().Get("dir")
	if dir == "__drives__" {
		var out []protocol.FileEntry
		for ch := 'A'; ch <= 'Z'; ch++ {
			root := fmt.Sprintf("%c:\\", ch)
			if _, err := os.Stat(root); err == nil {
				out = append(out, protocol.FileEntry{
					Name:  fmt.Sprintf("本地磁盘 (%c:)", ch),
					Path:  root,
					IsDir: true,
				})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"dir":     "此电脑 (全部磁盘)",
			"parent":  "",
			"entries": out,
		})
		return
	}

	home, _ := os.UserHomeDir()
	switch dir {
	case "", "received":
		dir = m.GetReceiveDir()
	case "desktop":
		dir = filepath.Join(home, "Desktop")
	case "downloads":
		dir = filepath.Join(home, "Downloads")
	case "documents":
		dir = filepath.Join(home, "Documents")
	}

	absDir, err := filepath.Abs(dir)
	if err != nil {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	entries, err := os.ReadDir(absDir)
	if err != nil {
		http.Error(w, "read dir failed: "+err.Error(), http.StatusBadRequest)
		return
	}

	out := make([]protocol.FileEntry, 0, len(entries))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, protocol.FileEntry{
			Name:    e.Name(),
			Path:    filepath.Join(absDir, e.Name()),
			IsDir:   e.IsDir(),
			Size:    info.Size(),
			ModTime: info.ModTime().Unix(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return out[i].ModTime > out[j].ModTime
	})

	parent := filepath.Dir(absDir)
	if parent == absDir {
		parent = "__drives__"
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"dir":     absDir,
		"parent":  parent,
		"entries": out,
	})
}

// HandleDownload serves a file from the host for full-speed LAN download with RFC 5987 UTF-8 filename support.
func (m *Manager) HandleDownload(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	absPath, err := filepath.Abs(p)
	if err != nil {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	base := filepath.Base(absPath)
	asciiFallback := strings.Map(func(r rune) rune {
		if r >= 0x20 && r <= 0x7E && r != '"' && r != '\\' {
			return r
		}
		return '_'
	}, base)
	if asciiFallback == "" {
		asciiFallback = "download.bin"
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, asciiFallback, url.PathEscape(base)))
	http.ServeFile(w, r, absPath)
}

// HandleOpenFolder opens ReceiveDir in downstairs Windows Explorer.
func (m *Manager) HandleOpenFolder(w http.ResponseWriter, r *http.Request) {
	dir := m.GetReceiveDir()
	_ = os.MkdirAll(dir, 0o755)
	cmd := exec.Command("explorer.exe", dir)
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "dir": dir})
}
