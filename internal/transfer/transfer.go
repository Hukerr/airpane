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

	"github.com/google/uuid"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

// Manager handles high-speed LAN file upload/download between client and host.
type Manager struct {
	mu         sync.RWMutex
	receiveDir string
}

func NewManager(receiveDir string) *Manager {
	if receiveDir == "" {
		kf := winapi.GetKnownUserFolders()
		receiveDir = filepath.Join(kf.Desktop, "AirPane_Received")
	}
	_ = winapi.AsOrdinary(func() error { return os.MkdirAll(receiveDir, 0o755) })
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
	_ = winapi.AsOrdinary(func() error { return os.MkdirAll(dir, 0o755) })
	m.mu.Lock()
	m.receiveDir = dir
	m.mu.Unlock()
}

var winReservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// SanitizeFilename produces a safe single Windows filename segment free of traversal,
// illegal filesystem characters, reserved device names, and NTFS length overflows.
func SanitizeFilename(filename string) string {
	s := strings.ReplaceAll(filename, "\\", "/")
	base := filepath.Base(strings.TrimSpace(s))
	base = strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, base)
	base = strings.TrimRight(strings.TrimSpace(base), ". ")
	if base == "" || base == "." || base == ".." {
		return "file.bin"
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if winReservedNames[strings.ToUpper(stem)] {
		stem = "_" + stem
	}
	// Keep plenty of headroom for " (9999)" suffix + ".airpane.part" under NTFS 255-char component limit
	if len([]rune(ext)) > 32 {
		ext = string([]rune(ext)[:32])
	}
	if runes := []rune(stem); len(runes) > 180 {
		stem = string(runes[:180])
	}
	if stem == "" {
		stem = "file"
	}
	return stem + ext
}

// reserveUniqueFile atomically reserves a non-existing path using O_CREATE|O_EXCL so parallel
// uploads of identically named files can NEVER truncate or corrupt each other!
func reserveUniqueFile(dir, filename string) (string, error) {
	base := SanitizeFilename(filename)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	tryReserve := func(cand string) (string, bool, error) {
		f, err := os.OpenFile(cand, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = f.Close()
			return cand, true, nil
		}
		if os.IsExist(err) {
			return "", false, nil
		}
		return "", false, err
	}

	if p, ok, err := tryReserve(filepath.Join(dir, base)); err != nil || ok {
		return p, err
	}
	for i := 1; i < 10000; i++ {
		cand := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if p, ok, err := tryReserve(cand); err != nil || ok {
			return p, err
		}
	}
	fallback := filepath.Join(dir, fmt.Sprintf("%s (%s)%s", stem, uuid.NewString()[:8], ext))
	p, ok, err := tryReserve(fallback)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("无法为文件分配唯一名称: %s", base)
	}
	return p, nil
}

func isVirtualRootDir(dir string) bool {
	d := strings.TrimSpace(dir)
	return d == "__drives__" || d == "此电脑 (全部磁盘)" || d == "此电脑"
}

func normalizeWindowsDirInput(dir string) string {
	d := strings.TrimSpace(dir)
	// Bare drive letter like "C:" -> "C:\" (otherwise filepath.Abs("C:") resolves to CWD on C:!)
	if len(d) == 2 && ((d[0] >= 'A' && d[0] <= 'Z') || (d[0] >= 'a' && d[0] <= 'z')) && d[1] == ':' {
		return strings.ToUpper(d[:1]) + `:\`
	}
	return d
}

func (m *Manager) resolveDirAlias(dir string) string {
	kf := winapi.GetKnownUserFolders()
	switch strings.TrimSpace(dir) {
	case "", "received":
		return m.GetReceiveDir()
	case "desktop":
		return kf.Desktop
	case "downloads":
		return kf.Downloads
	case "documents":
		return kf.Documents
	case "home":
		return kf.Home
	default:
		return normalizeWindowsDirInput(dir)
	}
}

func (m *Manager) quickPlaces() map[string]string {
	kf := winapi.GetKnownUserFolders()
	return map[string]string{
		"home":      kf.Home,
		"desktop":   kf.Desktop,
		"downloads": kf.Downloads,
		"documents": kf.Documents,
		"received":  m.GetReceiveDir(),
	}
}

// sanitizeRelSubdir safely resolves a relative folder path (e.g. "proj/sub") inside baseDir without traversal.
func sanitizeRelSubdir(baseDir, rel string) (string, error) {
	rel = strings.ReplaceAll(rel, "\\", "/")
	rel = strings.TrimSpace(rel)
	if rel == "" || rel == "." {
		return baseDir, nil
	}
	parts := strings.Split(rel, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." {
			continue
		}
		if p == ".." || strings.ContainsAny(p, ":*?\"<>|") || winReservedNames[strings.ToUpper(strings.TrimSuffix(p, filepath.Ext(p)))] {
			return "", fmt.Errorf("invalid relative path segment: %q", p)
		}
		cleanParts = append(cleanParts, p)
	}
	if len(cleanParts) == 0 {
		return baseDir, nil
	}
	joined := filepath.Join(append([]string{baseDir}, cleanParts...)...)
	relCheck, err := filepath.Rel(baseDir, joined)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("relative path escapes base directory")
	}
	return joined, nil
}

func writeAtomicStream(dstPath string, src io.Reader) (int64, error) {
	partPath := fmt.Sprintf("%s.%s.airpane.part", dstPath, uuid.NewString()[:8])
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.CopyBuffer(f, src, make([]byte, 512*1024))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(partPath)
		return 0, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(partPath)
		return 0, closeErr
	}
	if err := os.Rename(partPath, dstPath); err != nil {
		_ = os.Remove(partPath)
		return 0, err
	}
	return n, nil
}

// HandleUpload streams an uploaded file straight to disk without buffering the whole file in RAM.
// Supports optional ?dir=<targetDir> and ?rel=<relativeSubdir> for dual-pane directory & folder uploads.
func (m *Manager) HandleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rawDir := r.URL.Query().Get("dir")
	if isVirtualRootDir(rawDir) {
		http.Error(w, "不能直接上传到“此电脑”虚拟视图，请先进入具体磁盘或文件夹", http.StatusBadRequest)
		return
	}
	targetBase := m.resolveDirAlias(rawDir)
	absTarget, err := filepath.Abs(targetBase)
	if err != nil {
		http.Error(w, "invalid target dir", http.StatusBadRequest)
		return
	}
	recvDir, err := sanitizeRelSubdir(absTarget, r.URL.Query().Get("rel"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := os.MkdirAll(recvDir, 0o755); err != nil {
		http.Error(w, "create target dir failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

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
			dstPath, err := reserveUniqueFile(recvDir, fn)
			if err != nil {
				_ = part.Close()
				http.Error(w, "create file error: "+err.Error(), http.StatusInternalServerError)
				return
			}
			n, writeErr := writeAtomicStream(dstPath, part)
			_ = part.Close()
			if writeErr != nil {
				_ = os.Remove(dstPath)
				http.Error(w, "write file error: "+writeErr.Error(), http.StatusInternalServerError)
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
		dstPath, err := reserveUniqueFile(recvDir, filename)
		if err != nil {
			http.Error(w, "create file error: "+err.Error(), http.StatusInternalServerError)
			return
		}
		n, writeErr := writeAtomicStream(dstPath, r.Body)
		if writeErr != nil {
			_ = os.Remove(dstPath)
			http.Error(w, "write file error: "+writeErr.Error(), http.StatusInternalServerError)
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
	dir := strings.TrimSpace(r.URL.Query().Get("dir"))
	if isVirtualRootDir(dir) {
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
			"dir":     "__drives__",
			"parent":  "",
			"places":  m.quickPlaces(),
			"entries": out,
		})
		return
	}

	dir = m.resolveDirAlias(dir)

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
		fullPath := filepath.Join(absDir, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		isDir := e.IsDir()
		size := info.Size()
		// Properly classify Windows directory junctions / symlinks without breaking downloads
		if info.Mode()&os.ModeSymlink != 0 {
			st, stErr := os.Stat(fullPath)
			if stErr != nil {
				continue // skip broken symlink/junction
			}
			isDir = st.IsDir()
			if !isDir {
				size = st.Size()
			}
		}
		out = append(out, protocol.FileEntry{
			Name:    e.Name(),
			Path:    fullPath,
			IsDir:   isDir,
			Size:    size,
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
		"places":  m.quickPlaces(),
		"entries": out,
	})
}

// HandleMkdir creates a new subfolder inside the requested host directory.
func (m *Manager) HandleMkdir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Dir  string `json:"dir"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if isVirtualRootDir(req.Dir) {
		http.Error(w, "不能在“此电脑”视图中新建文件夹", http.StatusBadRequest)
		return
	}
	base := m.resolveDirAlias(req.Dir)
	absBase, err := filepath.Abs(base)
	if err != nil {
		http.Error(w, "invalid dir", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\:*?"<>|`) || winReservedNames[strings.ToUpper(strings.TrimSuffix(name, filepath.Ext(name)))] {
		http.Error(w, "文件夹名称不合法", http.StatusBadRequest)
		return
	}
	newPath := filepath.Join(absBase, name)
	if err := os.Mkdir(newPath, 0o755); err != nil {
		if os.IsExist(err) {
			http.Error(w, "同名文件夹已存在", http.StatusConflict)
			return
		}
		http.Error(w, "创建文件夹失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "path": newPath})
}

// HandleDownload serves a file from the host for full-speed LAN download with RFC 5987 UTF-8 filename support.
func (m *Manager) HandleDownload(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimSpace(r.URL.Query().Get("path"))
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

// HandleOpenFolder opens an existing host directory in Windows Explorer.
// Strictly verifies POST method and that target is an existing directory so explorer.exe can NEVER launch executables or URLs!
func (m *Manager) HandleOpenFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rawDir := r.URL.Query().Get("dir")
	if isVirtualRootDir(rawDir) {
		http.Error(w, "请先进入具体的本地文件夹后再打开", http.StatusBadRequest)
		return
	}
	dir := m.resolveDirAlias(rawDir)
	absDir, err := filepath.Abs(dir)
	if err != nil {
		http.Error(w, "invalid dir", http.StatusBadRequest)
		return
	}
	st, err := os.Stat(absDir)
	if err != nil || !st.IsDir() {
		http.Error(w, "目标不是有效的已存在文件夹", http.StatusBadRequest)
		return
	}
	cmd := exec.Command("explorer.exe", absDir)
	if winapi.StartOrdinary(cmd) == nil {
		go func() { _ = cmd.Wait() }()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "dir": absDir})
}
