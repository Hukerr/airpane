//go:build windows

package filesui

import (
	"bytes"
	"context"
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
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"airpane/internal/protocol"
	"airpane/internal/transfer"
	"airpane/internal/winapi"
)

// QueueState bundles the capped task list with monotonic completion counters so destination-pane
// auto-refresh keeps working even after more than maxCompletedHistory (60) completed transfers.
type QueueState struct {
	Tasks              []TransferTask `json:"tasks"`
	CompletedUploads   uint64         `json:"completed_uploads"`
	CompletedDownloads uint64         `json:"completed_downloads"`
}

// DirListing is returned by both local and remote directory browse operations.
type DirListing struct {
	Dir     string               `json:"dir"`
	Parent  string               `json:"parent"`
	Places  map[string]string    `json:"places"`
	Entries []protocol.FileEntry `json:"entries"`
}

// RemoteItem identifies a file or folder selected in the remote pane for download.
type RemoteItem struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size"`
}

// TransferTask tracks a single file or recursive folder transfer at LAN line speed.
type TransferTask struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Direction  string  `json:"direction"` // "upload" | "download"
	IsDir      bool    `json:"is_dir"`
	Status     string  `json:"status"` // "queued" | "running" | "done" | "error" | "canceled"
	SrcPath    string  `json:"src_path"`
	DstPath    string  `json:"dst_path"`
	DoneBytes  int64   `json:"done_bytes"`
	TotalBytes int64   `json:"total_bytes"`
	FilesDone  int     `json:"files_done"`
	FilesTotal int     `json:"files_total"`
	SpeedBps   float64 `json:"speed_bps"`
	Error      string  `json:"error,omitempty"`
	CreatedAt  int64   `json:"created_at"`
}

type queuedJob struct {
	task        *TransferTask
	ctx         context.Context
	cancel      context.CancelFunc
	localPath   string
	remoteDir   string
	remoteItem  RemoteItem
	localDstDir string
}

// Engine executes direct disk-to-HTTP and HTTP-to-disk streaming transfers in pure Go
// without buffering files inside WebView2 JS memory (supports multi-GB files & recursive folders).
type Engine struct {
	hostBase string
	pin      string
	client   *http.Client
	metaCli  *http.Client

	mu                 sync.RWMutex
	order              []string
	tasks              map[string]*TransferTask
	cancels            map[string]context.CancelFunc
	pending            []*queuedJob
	completedUploads   uint64
	completedDownloads uint64
	wakeCh             chan struct{}
	stopCh             chan struct{}
	closed             atomic.Bool
	onChange           func()
}

const maxCompletedHistory = 60

func NewEngine(hostAddr, pin string, onChange func()) *Engine {
	norm := protocol.NormalizeHostAddr(hostAddr)
	base := strings.TrimRight(strings.TrimSpace(hostAddr), "/")
	if norm != "" {
		base = "http://" + norm
	} else if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	lanTr := winapi.NewDirectLANTransport()
	e := &Engine{
		hostBase: base,
		pin:      pin,
		client:   &http.Client{Timeout: 0, Transport: lanTr}, // streaming transfers have no hard wall timeout
		metaCli:  &http.Client{Timeout: 8 * time.Second, Transport: lanTr},
		tasks:    make(map[string]*TransferTask),
		cancels:  make(map[string]context.CancelFunc),
		wakeCh:   make(chan struct{}, 1),
		stopCh:   make(chan struct{}),
		onChange: onChange,
	}
	// 2 parallel workers saturate 2.5Gbps LAN without disk thrashing
	for i := 0; i < 2; i++ {
		go e.workerLoop()
	}
	return e
}

func (e *Engine) Close() {
	e.mu.Lock()
	if e.closed.Swap(true) {
		e.mu.Unlock()
		return
	}
	for id, cancel := range e.cancels {
		cancel()
		if t, ok := e.tasks[id]; ok && (t.Status == "queued" || t.Status == "running") {
			t.Status = "canceled"
			t.SpeedBps = 0
		}
	}
	e.mu.Unlock()
	close(e.stopCh)
	e.notify()
}

func (e *Engine) signalWorker() {
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

func (e *Engine) popNextJob() *queuedJob {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.pending) == 0 {
		return nil
	}
	job := e.pending[0]
	e.pending[0] = nil
	e.pending = e.pending[1:]
	if len(e.pending) == 0 {
		e.pending = nil
	}
	return job
}

// pruneHistoryLocked caps finished task records at maxCompletedHistory so long sessions never bloat RAM or UI DOM.
func (e *Engine) pruneHistoryLocked() {
	finished := 0
	for _, id := range e.order {
		if t, ok := e.tasks[id]; ok && t.Status != "running" && t.Status != "queued" {
			finished++
		}
	}
	if finished <= maxCompletedHistory {
		return
	}
	toDrop := finished - maxCompletedHistory
	kept := make([]string, 0, len(e.order))
	for _, id := range e.order {
		t, ok := e.tasks[id]
		if !ok {
			continue
		}
		if toDrop > 0 && t.Status != "running" && t.Status != "queued" {
			delete(e.tasks, id)
			delete(e.cancels, id)
			toDrop--
			continue
		}
		kept = append(kept, id)
	}
	e.order = kept
}

func (e *Engine) notify() {
	if e.onChange != nil {
		e.onChange()
	}
}

func (e *Engine) HasActiveTasks() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, t := range e.tasks {
		if t.Status == "running" || t.Status == "queued" {
			return true
		}
	}
	return false
}

func (e *Engine) Snapshot() []TransferTask {
	return e.QueueSnapshot().Tasks
}

func (e *Engine) QueueSnapshot() QueueState {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]TransferTask, 0, len(e.order))
	for i := len(e.order) - 1; i >= 0; i-- {
		if t, ok := e.tasks[e.order[i]]; ok {
			out = append(out, *t)
		}
	}
	return QueueState{
		Tasks:              out,
		CompletedUploads:   e.completedUploads,
		CompletedDownloads: e.completedDownloads,
	}
}

func localQuickPlaces() map[string]string {
	kf := winapi.GetKnownUserFolders()
	return map[string]string{
		"home":      kf.Home,
		"desktop":   kf.Desktop,
		"downloads": kf.Downloads,
		"documents": kf.Documents,
	}
}

func isVirtualDrivesDir(dir string) bool {
	d := strings.TrimSpace(dir)
	return d == "__drives__" || d == "此电脑 (全部磁盘)" || d == "此电脑"
}

func normalizeLocalDriveInput(dir string) string {
	d := strings.TrimSpace(dir)
	if len(d) == 2 && ((d[0] >= 'A' && d[0] <= 'Z') || (d[0] >= 'a' && d[0] <= 'z')) && d[1] == ':' {
		return strings.ToUpper(d[:1]) + `:\`
	}
	return d
}

func resolveLocalAlias(dir string) string {
	kf := winapi.GetKnownUserFolders()
	switch strings.TrimSpace(dir) {
	case "", "desktop":
		return kf.Desktop
	case "downloads":
		return kf.Downloads
	case "documents":
		return kf.Documents
	case "home":
		return kf.Home
	default:
		return normalizeLocalDriveInput(dir)
	}
}

func (e *Engine) ListLocal(dir string) (DirListing, error) {
	if isVirtualDrivesDir(dir) {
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
		return DirListing{
			Dir:     "__drives__",
			Parent:  "",
			Places:  localQuickPlaces(),
			Entries: out,
		}, nil
	}

	absDir, err := filepath.Abs(resolveLocalAlias(dir))
	if err != nil {
		return DirListing{}, err
	}
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return DirListing{}, err
	}
	out := make([]protocol.FileEntry, 0, len(entries))
	for _, entry := range entries {
		full := filepath.Join(absDir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		isDir := entry.IsDir()
		size := info.Size()
		if info.Mode()&os.ModeSymlink != 0 {
			st, stErr := os.Stat(full)
			if stErr != nil {
				continue
			}
			isDir = st.IsDir()
			if !isDir {
				size = st.Size()
			}
		}
		out = append(out, protocol.FileEntry{
			Name:    entry.Name(),
			Path:    full,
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
	return DirListing{
		Dir:     absDir,
		Parent:  parent,
		Places:  localQuickPlaces(),
		Entries: out,
	}, nil
}

func (e *Engine) MkdirLocal(dir, name string) (string, error) {
	if isVirtualDrivesDir(dir) {
		return "", fmt.Errorf("不能在“此电脑”视图中新建文件夹")
	}
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\:*?"<>|`) {
		return "", fmt.Errorf("文件夹名称不合法")
	}
	absDir, err := filepath.Abs(resolveLocalAlias(dir))
	if err != nil {
		return "", err
	}
	target := filepath.Join(absDir, name)
	if err := os.Mkdir(target, 0o755); err != nil {
		if os.IsExist(err) {
			return "", fmt.Errorf("同名文件夹已存在")
		}
		return "", err
	}
	return target, nil
}

func (e *Engine) OpenLocalDir(dir string) error {
	if isVirtualDrivesDir(dir) {
		return fmt.Errorf("请先进入具体磁盘或文件夹")
	}
	absDir, err := filepath.Abs(resolveLocalAlias(dir))
	if err != nil {
		return err
	}
	st, err := os.Stat(absDir)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("目标不是有效的文件夹")
	}
	cmd := exec.Command("explorer.exe", absDir)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (e *Engine) ListRemote(dir string) (DirListing, error) {
	return e.ListRemoteWithContext(context.Background(), dir)
}

func (e *Engine) ListRemoteWithContext(ctx context.Context, dir string) (DirListing, error) {
	u := e.hostBase + "/api/files/list?dir=" + url.QueryEscape(dir)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return DirListing{}, err
	}
	req.Header.Set("X-AirPane-PIN", e.pin)
	resp, err := e.metaCli.Do(req)
	if err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "timeout") || strings.Contains(low, "deadline") {
			return DirListing{}, fmt.Errorf("连接被控端超时，请确认对方已运行 AirPane 且防火墙已放行")
		}
		if strings.Contains(low, "refused") {
			return DirListing{}, fmt.Errorf("被控端拒绝连接，请核对对方已启动 AirPane 且端口号一致")
		}
		return DirListing{}, fmt.Errorf("无法连接被控端：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return DirListing{}, fmt.Errorf("PIN 码错误，请在主界面更新该设备的连接 PIN 码后重试")
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return DirListing{}, fmt.Errorf("%s", strings.TrimSpace(string(b)))
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return DirListing{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var res DirListing
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return DirListing{}, err
	}
	return res, nil
}

func (e *Engine) MkdirRemote(dir, name string) error {
	payload, _ := json.Marshal(map[string]string{"dir": dir, "name": name})
	req, err := http.NewRequest(http.MethodPost, e.hostBase+"/api/files/mkdir", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AirPane-PIN", e.pin)
	resp, err := e.metaCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s", strings.TrimSpace(string(b)))
	}
	return nil
}

func (e *Engine) OpenRemoteDir(dir string) error {
	u := e.hostBase + "/api/files/open?dir=" + url.QueryEscape(dir)
	req, err := http.NewRequest(http.MethodPost, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-AirPane-PIN", e.pin)
	resp, err := e.metaCli.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (e *Engine) EnqueueUploads(localPaths []string, remoteTargetDir string) []TransferTask {
	if isVirtualDrivesDir(remoteTargetDir) {
		return nil
	}
	var added []TransferTask
	for _, lp := range localPaths {
		info, err := os.Stat(lp)
		if err != nil {
			continue
		}
		id := uuid.NewString()[:8]
		ctx, cancel := context.WithCancel(context.Background())
		t := &TransferTask{
			ID:         id,
			Name:       filepath.Base(lp),
			Direction:  "upload",
			IsDir:      info.IsDir(),
			Status:     "queued",
			SrcPath:    lp,
			DstPath:    remoteTargetDir,
			TotalBytes: info.Size(),
			FilesTotal: 1,
			CreatedAt:  time.Now().Unix(),
		}
		if info.IsDir() {
			t.TotalBytes = 0
		}
		job := &queuedJob{
			task:      t,
			ctx:       ctx,
			cancel:    cancel,
			localPath: lp,
			remoteDir: remoteTargetDir,
		}
		e.mu.Lock()
		if e.closed.Load() {
			e.mu.Unlock()
			cancel()
			return added
		}
		e.order = append(e.order, id)
		e.tasks[id] = t
		e.cancels[id] = cancel
		e.pending = append(e.pending, job)
		e.mu.Unlock()
		added = append(added, *t)
	}
	if len(added) > 0 {
		e.signalWorker()
		e.notify()
	}
	return added
}

func (e *Engine) EnqueueDownloads(items []RemoteItem, localTargetDir string) []TransferTask {
	if isVirtualDrivesDir(localTargetDir) {
		return nil
	}
	absLocal, err := filepath.Abs(resolveLocalAlias(localTargetDir))
	if err != nil {
		return nil
	}
	var added []TransferTask
	for _, item := range items {
		if item.Path == "" {
			continue
		}
		id := uuid.NewString()[:8]
		ctx, cancel := context.WithCancel(context.Background())
		total := item.Size
		if item.IsDir {
			total = 0
		}
		t := &TransferTask{
			ID:         id,
			Name:       item.Name,
			Direction:  "download",
			IsDir:      item.IsDir,
			Status:     "queued",
			SrcPath:    item.Path,
			DstPath:    absLocal,
			TotalBytes: total,
			FilesTotal: 1,
			CreatedAt:  time.Now().Unix(),
		}
		job := &queuedJob{
			task:        t,
			ctx:         ctx,
			cancel:      cancel,
			remoteItem:  item,
			localDstDir: absLocal,
		}
		e.mu.Lock()
		if e.closed.Load() {
			e.mu.Unlock()
			cancel()
			return added
		}
		e.order = append(e.order, id)
		e.tasks[id] = t
		e.cancels[id] = cancel
		e.pending = append(e.pending, job)
		e.mu.Unlock()
		added = append(added, *t)
	}
	if len(added) > 0 {
		e.signalWorker()
		e.notify()
	}
	return added
}

func (e *Engine) CancelTask(id string) {
	e.mu.Lock()
	if cancel, ok := e.cancels[id]; ok {
		cancel()
	}
	if t, ok := e.tasks[id]; ok && (t.Status == "queued" || t.Status == "running") {
		t.Status = "canceled"
		t.SpeedBps = 0
	}
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) CancelAll() {
	e.mu.Lock()
	for id, cancel := range e.cancels {
		cancel()
		if t, ok := e.tasks[id]; ok && (t.Status == "queued" || t.Status == "running") {
			t.Status = "canceled"
			t.SpeedBps = 0
		}
	}
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) ClearCompleted() {
	e.mu.Lock()
	kept := make([]string, 0, len(e.order))
	for _, id := range e.order {
		t, ok := e.tasks[id]
		if !ok {
			continue
		}
		if t.Status == "running" || t.Status == "queued" {
			kept = append(kept, id)
		} else {
			delete(e.tasks, id)
			delete(e.cancels, id)
		}
	}
	e.order = kept
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) workerLoop() {
	for {
		job := e.popNextJob()
		if job == nil {
			select {
			case <-e.stopCh:
				return
			case <-e.wakeCh:
				continue
			}
		}
		if job.ctx.Err() != nil {
			continue
		}
		// Wake sibling worker immediately if more jobs are waiting
		e.signalWorker()

		e.mu.Lock()
		if job.task.Status == "canceled" {
			e.mu.Unlock()
			continue
		}
		job.task.Status = "running"
		e.mu.Unlock()
		e.notify()

		var err error
		if job.task.Direction == "upload" {
			err = e.runUploadJob(job)
		} else {
			err = e.runDownloadJob(job)
		}

		e.mu.Lock()
		job.task.SpeedBps = 0
		if job.ctx.Err() != nil {
			job.task.Status = "canceled"
		} else if err != nil {
			job.task.Status = "error"
			job.task.Error = err.Error()
		} else {
			job.task.Status = "done"
			if job.task.TotalBytes > 0 {
				job.task.DoneBytes = job.task.TotalBytes
			}
			job.task.FilesDone = job.task.FilesTotal
			if job.task.Direction == "upload" {
				e.completedUploads++
			} else {
				e.completedDownloads++
			}
		}
		e.pruneHistoryLocked()
		e.mu.Unlock()
		job.cancel()
		e.notify()
	}
}

type progressMeter struct {
	engine     *Engine
	task       *TransferTask
	lastTick   time.Time
	lastBytes  int64
	cumBytes   int64
}

func newProgressMeter(e *Engine, t *TransferTask) *progressMeter {
	return &progressMeter{engine: e, task: t, lastTick: time.Now()}
}

func (pm *progressMeter) add(n int64) {
	pm.cumBytes += n
	now := time.Now()
	dt := now.Sub(pm.lastTick).Seconds()
	if dt >= 0.15 {
		bps := float64(pm.cumBytes-pm.lastBytes) / dt
		pm.engine.mu.Lock()
		if pm.task.Status == "running" {
			pm.task.DoneBytes = pm.cumBytes
			if pm.task.SpeedBps == 0 {
				pm.task.SpeedBps = bps
			} else {
				pm.task.SpeedBps = pm.task.SpeedBps*0.5 + bps*0.5
			}
		}
		pm.engine.mu.Unlock()
		pm.lastTick = now
		pm.lastBytes = pm.cumBytes
	} else {
		pm.engine.mu.Lock()
		if pm.task.Status == "running" {
			pm.task.DoneBytes = pm.cumBytes
		}
		pm.engine.mu.Unlock()
	}
}

type meteredReader struct {
	r     io.Reader
	meter *progressMeter
}

func (mr *meteredReader) Read(p []byte) (int, error) {
	n, err := mr.r.Read(p)
	if n > 0 {
		mr.meter.add(int64(n))
	}
	return n, err
}

func (e *Engine) runUploadJob(job *queuedJob) error {
	type uploadEntry struct {
		fullPath string
		relDir   string
		size     int64
	}
	var files []uploadEntry
	var subDirs []string
	var totalBytes int64

	info, err := os.Stat(job.localPath)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		files = append(files, uploadEntry{fullPath: job.localPath, relDir: "", size: info.Size()})
		totalBytes = info.Size()
	} else {
		rootName := filepath.Base(job.localPath)
		err = filepath.WalkDir(job.localPath, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if job.ctx.Err() != nil {
				return job.ctx.Err()
			}
			if d.Type()&os.ModeSymlink != 0 {
				// Skip symlinks / Windows directory junctions to avoid cycles or handle-open errors
				return nil
			}
			if d.IsDir() {
				relDir, relErr := filepath.Rel(job.localPath, p)
				if relErr == nil && relDir != "" && relDir != "." {
					subDirs = append(subDirs, filepath.ToSlash(filepath.Join(rootName, relDir)))
				}
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			relFromRoot, _ := filepath.Rel(job.localPath, filepath.Dir(p))
			relSub := rootName
			if relFromRoot != "" && relFromRoot != "." {
				relSub = filepath.ToSlash(filepath.Join(rootName, relFromRoot))
			}
			files = append(files, uploadEntry{fullPath: p, relDir: relSub, size: fi.Size()})
			totalBytes += fi.Size()
			return nil
		})
		if err != nil {
			return err
		}
		// Ensure root folder and any empty subfolders exist on the remote host too
		if len(files) == 0 || len(subDirs) > 0 {
			_ = e.MkdirRemote(job.remoteDir, rootName)
			for _, rel := range subDirs {
				parts := strings.Split(rel, "/")
				curDir := job.remoteDir
				for _, seg := range parts {
					_ = e.MkdirRemote(curDir, seg)
					curDir = filepath.Join(curDir, seg)
				}
			}
			if len(files) == 0 {
				return nil
			}
		}
	}

	e.mu.Lock()
	job.task.TotalBytes = totalBytes
	job.task.FilesTotal = len(files)
	e.mu.Unlock()

	meter := newProgressMeter(e, job.task)
	for idx, fItem := range files {
		if job.ctx.Err() != nil {
			return job.ctx.Err()
		}
		f, err := os.Open(fItem.fullPath)
		if err != nil {
			return err
		}
		// Re-stat right after open so mid-transfer file size edits never abort net/http ContentLength!
		st, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return err
		}
		exactSize := st.Size()
		var body io.Reader
		if exactSize == 0 {
			body = http.NoBody
		} else {
			body = &meteredReader{r: io.LimitReader(f, exactSize), meter: meter}
		}
		u := fmt.Sprintf("%s/api/files/upload?dir=%s&rel=%s&name=%s",
			e.hostBase,
			url.QueryEscape(job.remoteDir),
			url.QueryEscape(fItem.relDir),
			url.QueryEscape(filepath.Base(fItem.fullPath)),
		)
		req, err := http.NewRequestWithContext(job.ctx, http.MethodPost, u, body)
		if err != nil {
			_ = f.Close()
			return err
		}
		req.ContentLength = exactSize
		req.Header.Set("X-AirPane-PIN", e.pin)
		req.Header.Set("Content-Type", "application/octet-stream")

		resp, err := e.client.Do(req)
		_ = f.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			return fmt.Errorf("上传失败 (%d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
		}
		_ = resp.Body.Close()

		e.mu.Lock()
		job.task.FilesDone = idx + 1
		e.mu.Unlock()
	}
	return nil
}

// validateDownloadSegment strictly rejects path traversal, separators, drive prefixes, and illegal names
// supplied by a remote host so downloaded files/folders can NEVER escape job.localDstDir.
func validateDownloadSegment(name string) (string, error) {
	raw := strings.TrimSpace(name)
	if raw == "" || raw == "." || raw == ".." || strings.ContainsAny(raw, `/\`) {
		return "", fmt.Errorf("远端返回了非法文件名（疑似路径穿越）: %q", name)
	}
	clean := transfer.SanitizeFilename(raw)
	if clean == "" || clean == "." || clean == ".." {
		return "", fmt.Errorf("远端文件名不合法: %q", name)
	}
	return clean, nil
}

func safeJoinContained(baseAbs, seg string) (string, error) {
	clean, err := validateDownloadSegment(seg)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(baseAbs, clean)
	absJoined, err := filepath.Abs(joined)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(baseAbs, absJoined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("远端路径越界，已拒绝写入: %q", seg)
	}
	return absJoined, nil
}

func reserveUniqueLocalFile(dir, name string) (string, error) {
	clean, err := validateDownloadSegment(name)
	if err != nil {
		return "", err
	}
	ext := filepath.Ext(clean)
	stem := strings.TrimSuffix(clean, ext)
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
	if p, ok, err := tryReserve(filepath.Join(dir, clean)); err != nil || ok {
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
		return "", fmt.Errorf("无法为下载文件分配唯一路径: %s", clean)
	}
	return p, nil
}

func (e *Engine) runDownloadJob(job *queuedJob) error {
	absRoot, err := filepath.Abs(job.localDstDir)
	if err != nil {
		return err
	}
	type dlEntry struct {
		remotePath string
		localDir   string
		name       string
		size       int64
	}
	var files []dlEntry
	var totalBytes int64

	if !job.remoteItem.IsDir {
		cleanName, err := validateDownloadSegment(job.remoteItem.Name)
		if err != nil {
			return err
		}
		files = append(files, dlEntry{
			remotePath: job.remoteItem.Path,
			localDir:   absRoot,
			name:       cleanName,
			size:       job.remoteItem.Size,
		})
		totalBytes = job.remoteItem.Size
	} else {
		// Recursively collect remote folder entries with strict containment & context cancellation
		var walkRemote func(remoteDir, localSub string) error
		walkRemote = func(remoteDir, localSub string) error {
			if job.ctx.Err() != nil {
				return job.ctx.Err()
			}
			listing, err := e.ListRemoteWithContext(job.ctx, remoteDir)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(localSub, 0o755); err != nil {
				return err
			}
			for _, ent := range listing.Entries {
				if ent.IsDir {
					nextSub, err := safeJoinContained(localSub, ent.Name)
					if err != nil {
						return err
					}
					if err := walkRemote(ent.Path, nextSub); err != nil {
						return err
					}
				} else {
					cleanName, err := validateDownloadSegment(ent.Name)
					if err != nil {
						return err
					}
					files = append(files, dlEntry{
						remotePath: ent.Path,
						localDir:   localSub,
						name:       cleanName,
						size:       ent.Size,
					})
					totalBytes += ent.Size
				}
			}
			return nil
		}
		rootLocal, err := safeJoinContained(absRoot, job.remoteItem.Name)
		if err != nil {
			return err
		}
		if err := walkRemote(job.remoteItem.Path, rootLocal); err != nil {
			return err
		}
		if len(files) == 0 {
			return os.MkdirAll(rootLocal, 0o755)
		}
	}

	e.mu.Lock()
	job.task.TotalBytes = totalBytes
	job.task.FilesTotal = len(files)
	e.mu.Unlock()

	meter := newProgressMeter(e, job.task)
	buf := make([]byte, 512*1024)
	for idx, fItem := range files {
		if job.ctx.Err() != nil {
			return job.ctx.Err()
		}
		if err := os.MkdirAll(fItem.localDir, 0o755); err != nil {
			return err
		}
		u := e.hostBase + "/api/files/download?path=" + url.QueryEscape(fItem.remotePath)
		req, err := http.NewRequestWithContext(job.ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("X-AirPane-PIN", e.pin)
		resp, err := e.client.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			return fmt.Errorf("下载失败 (%d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
		}
		dst, err := reserveUniqueLocalFile(fItem.localDir, fItem.name)
		if err != nil {
			_ = resp.Body.Close()
			return err
		}
		partPath := fmt.Sprintf("%s.%s.airpane.part", dst, uuid.NewString()[:8])
		out, err := os.OpenFile(partPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			_ = os.Remove(dst)
			_ = resp.Body.Close()
			return err
		}
		written, copyErr := io.CopyBuffer(out, &meteredReader{r: resp.Body, meter: meter}, buf)
		closeErr := out.Close()
		_ = resp.Body.Close()
		if copyErr != nil {
			_ = os.Remove(partPath)
			_ = os.Remove(dst)
			return copyErr
		}
		if closeErr != nil {
			_ = os.Remove(partPath)
			_ = os.Remove(dst)
			return closeErr
		}
		if resp.ContentLength >= 0 && written != resp.ContentLength {
			_ = os.Remove(partPath)
			_ = os.Remove(dst)
			return fmt.Errorf("下载不完整：期望 %d 字节，实际接收 %d 字节", resp.ContentLength, written)
		}
		if err := os.Rename(partPath, dst); err != nil {
			_ = os.Remove(partPath)
			_ = os.Remove(dst)
			return err
		}
		e.mu.Lock()
		job.task.FilesDone = idx + 1
		e.mu.Unlock()
	}
	return nil
}
