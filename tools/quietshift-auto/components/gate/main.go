// QuietShift's one-shot machine installer. Build it for ONE application and
// install it in a directory writable only by system administrators. No daemon,
// network-selected destination, shell, execution of supplied bytes or service API.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var pinned string // set by the app installer build, never read from the client
var invalid = errors.New("invalid installation")
var cancelled = errors.New("authorization cancelled")
var hex64 = regexp.MustCompile("^[a-f0-9]{64}$")
var part = regexp.MustCompile("^[A-Za-z0-9_-][A-Za-z0-9_.-]*$")
var device = regexp.MustCompile("^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])([.]|$)")

type trust struct {
	Dir     string
	ID      string
	Target  string
	Minimum uint64
	Public  []byte
}
type file struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	SHA  string `json:"sha256"`
	Exec bool   `json:"exec"`
}

func verify(t trust, signed []byte) ([]file, string, error) {
	if len(t.Public) != ed25519.PublicKeySize || len(signed) <= 64 ||
		!ed25519.Verify(t.Public, signed[64:], signed[:64]) {
		return nil, "", invalid
	}
	parts := bytes.SplitN(signed[64:], []byte("\n"), 5)
	if len(parts) != 5 || string(parts[0]) != "quietshift/protected/1" ||
		string(parts[1]) != t.ID || string(parts[2]) != t.Target {
		return nil, "", invalid
	}
	n, err := strconv.ParseUint(string(parts[3]), 10, 53)
	if err != nil || n < t.Minimum || n == 0 {
		return nil, "", invalid
	}
	var files []file
	if json.Unmarshal(parts[4], &files) != nil || len(files) == 0 || len(files) > 256 {
		return nil, "", invalid
	}
	canonical, _ := json.Marshal(files)
	if !bytes.Equal(parts[4], canonical) {
		return nil, "", invalid
	}
	remain := int64(2 << 30)
	seen := make(map[string]bool)
	for _, f := range files {
		id := strings.ToUpper(f.Name)
		if len(id) > 180 || seen[id] || !hex64.MatchString(f.SHA) || f.Size < 0 || f.Size > remain ||
			!filepath.IsLocal(filepath.FromSlash(id)) {
			return nil, "", invalid
		}
		for _, p := range strings.Split(id, "/") {
			if !part.MatchString(p) || strings.HasSuffix(p, ".") || device.MatchString(p) {
				return nil, "", invalid
			}
		}
		seen[id] = true
		remain -= f.Size
	}
	return files, fmt.Sprintf("%x", sha256.Sum256(canonical)), nil
}

func put(stage string, f file, in io.Reader) error {
	output := filepath.Join(stage, filepath.FromSlash(f.Name))
	if err := os.MkdirAll(filepath.Dir(output), 0755); err != nil {
		return err
	}
	mode := os.FileMode(0644)
	if f.Exec {
		mode = 0755
	}
	dst, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.CopyN(io.MultiWriter(dst, h), in, f.Size)
	if err == nil {
		err = dst.Sync()
	}
	closed := dst.Close()
	if err != nil || closed != nil || hex.EncodeToString(h.Sum(nil)) != f.SHA {
		return invalid
	}
	return nil
}

// The only parameter that selects an output directory is its computed digest.
// Never truncate or merge with any previous installation.
func install(t trust, root string, in io.Reader) error {
	var n uint32
	if binary.Read(in, binary.BigEndian, &n) != nil || n > 131072+64 || n <= 64 {
		return invalid
	}
	raw := make([]byte, n)
	if _, err := io.ReadFull(in, raw); err != nil {
		return err
	}
	files, digest, err := verify(t, raw)
	if err != nil {
		return err
	}
	if err = os.Mkdir(root, 0755); err != nil && !os.IsExist(err) {
		return err
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil || !strings.EqualFold(real, root) {
		return invalid
	}
	if runtime.GOOS == "linux" && real != root {
		return invalid
	}
	final := filepath.Join(root, digest)
	if _, err = os.Lstat(final); !os.IsNotExist(err) {
		return invalid
	}
	stage, err := os.MkdirTemp(root, ".pending-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	for _, f := range files {
		if err = put(stage, f, in); err != nil {
			return err
		}
	}
	if runtime.GOOS != "windows" {
		if err = os.Chmod(stage, 0755); err != nil {
			return err
		}
	}
	if err = os.Rename(stage, final); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		parent, err := os.Open(root)
		if err != nil {
			return err
		}
		defer parent.Close()
		return parent.Sync()
	}
	return nil
}

// Reject a relocated copy before prompting and again in the elevated process.
// The installer is responsible for the ACL of this fixed directory and its parents.
func installed(t trust, exe string) bool {
	if !filepath.IsAbs(t.Dir) || filepath.Clean(t.Dir) != t.Dir || t.Dir == filepath.Dir(t.Dir) {
		return false
	}
	name := "qs-gate"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return false
	}
	expected := filepath.Join(t.Dir, name)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(real, expected) && strings.EqualFold(exe, expected)
	}
	return real == expected && exe == expected
}

func run() error {
	if len(os.Args) != 4 || !hex64.MatchString(os.Args[3]) {
		return invalid
	}
	port, err := strconv.ParseUint(os.Args[2], 10, 16)
	if err != nil || port == 0 || strconv.FormatUint(port, 10) != os.Args[2] {
		return invalid
	}
	var t trust
	raw, err := base64.StdEncoding.DecodeString(pinned)
	arch := map[string]string{"amd64": "x64", "arm64": "arm64", "386": "ia32"}[runtime.GOARCH]
	platform := map[string]string{"windows": "win32", "linux": "linux"}[runtime.GOOS]
	if err != nil || json.Unmarshal(raw, &t) != nil || t.ID == "" || t.Minimum == 0 ||
		platform == "" || arch == "" || t.Target != platform+"-"+arch {
		return invalid
	}
	exe, err := os.Executable()
	if err != nil || !installed(t, exe) {
		return invalid
	}
	if os.Args[1] == "--authorize" {
		return elevate(exe, os.Args[2:])
	}
	if os.Args[1] != "--apply" || !elevated() {
		return invalid
	}
	conn, err := net.DialTimeout("tcp4", "127.0.0.1:"+os.Args[2], 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Minute))
	if _, err = io.WriteString(conn, os.Args[3]); err != nil {
		return err
	}
	return install(t, filepath.Join(filepath.Dir(exe), "component-machine"), conn)
}

func main() {
	if err := run(); err != nil {
		if errors.Is(err, cancelled) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}
