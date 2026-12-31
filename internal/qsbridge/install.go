//go:build windows

// Package qsbridge installs QuietShift Auto's immutable bootstrap and invokes
// its native adapter. Node and its installation always run as the signed-in user.
package qsbridge

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"airpane"
	"airpane/internal/qsnative"
	"airpane/internal/winapi"
)

var BundledVersion = qsnative.Version
var bundled = BundledVersion

var ErrUnavailable = errors.New("QuietShift bridge unavailable")
var ErrConflict = errors.New("QuietShift bridge disagrees with native verification")

type bundle struct {
	files []*zip.File
	id    string
}

// The only source of executable bytes/paths is the archive linked at build time.
var embedded = sync.OnceValues(func() (*bundle, error) {
	return openBundle(airpane.BridgeArchive)
})

func openBundle(data string) (*bundle, error) {
	z, err := zip.NewReader(strings.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	required := map[string]bool{"runtime/node.exe": true, "runtime/LICENSE": true, "start.cjs": true,
		"quietshift.auto.json": true, "bootstrap/trust.json": true, "bootstrap/loader.cjs": true,
		"package.json": true, "bootstrap/sdk-clock.cjs": true, "bootstrap/store.cjs": true, "bootstrap/install.cjs": true,
		"bootstrap/policy.cjs": true, "bootstrap/clock.cjs": true, "bootstrap/controls.cjs": true,
		"component-check.cjs": true, "components/manifest.cjs": true, "components/review.cjs": true, "sdk/auto/components.cjs": true, "components/bridge.cjs": true,
		"components/index.cjs": true, "components/slots.cjs": true, "components/machine.cjs": true,
		"components/windows.cjs": true, "components/desktop.cjs": true, "components/installer.ps1": true,
		"components/https.cjs": true, "bootstrap/probe.cjs": true, "bootstrap/format.cjs": true, "bootstrap/switch.cjs": true,
		"native.cjs": true, "sdk/quietshift-native/image.cjs": true, "diagnostics/journal.cjs": true, "LICENSE": true}
	seen := make(map[string]bool, len(z.File))
	h := sha256.New()
	for _, f := range z.File {
		key := strings.ToLower(f.Name)
		if _, err := hex.DecodeString(f.Comment); err != nil || seen[key] {
			return nil, ErrUnavailable
		}
		seen[key] = true
		if !fs.ValidPath(f.Name) || !filepath.IsLocal(f.Name) || strings.ContainsAny(f.Name, "\\:") || !f.Mode().IsRegular() || len(f.Comment) != 64 {
			return nil, ErrUnavailable
		}
		fmt.Fprintf(h, "%s\x00%s\n", f.Name, f.Comment)
		delete(required, f.Name)
	}
	if len(required) > 0 || seen["quietshift.tools.json"] || !versionOK(bundled) {
		return nil, ErrUnavailable
	}
	return &bundle{z.File, hex.EncodeToString(h.Sum(nil))}, nil
}
func regular(path string, dir bool) bool {
	fi, err := os.Lstat(path)
	if err != nil || fi.IsDir() != dir || (!dir && !fi.Mode().IsRegular()) {
		return false
	}
	st, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	return ok && st.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func (b *bundle) verify(root string) error {
	want := make(map[string]*zip.File, len(b.files))
	for _, f := range b.files {
		want[filepath.Join(root, f.Name)] = f
	}
	// Verify every file on every invocation, sharing only scratch space.
	buffer := make([]byte, 64<<10)
	h := sha256.New()
	err := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !regular(name, d.IsDir()) {
			return ErrUnavailable
		}
		if d.IsDir() {
			return nil
		}
		spec := want[name]
		if spec == nil {
			return ErrUnavailable
		}
		r, err := os.Open(name)
		if err != nil {
			return err
		}
		defer r.Close()
		h.Reset()
		n, err := io.CopyBuffer(h, io.LimitReader(r, int64(spec.UncompressedSize64)+1), buffer)
		if err != nil || uint64(n) != spec.UncompressedSize64 || hex.EncodeToString(h.Sum(nil)) != spec.Comment {
			return ErrUnavailable
		}
		delete(want, name)
		return nil
	})
	if err != nil || len(want) != 0 {
		return ErrUnavailable
	}
	return nil
}

func unpack(root string, entry *zip.File) error {
	dest := filepath.Join(root, entry.Name)
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	r, err := entry.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	return errors.Join(err, f.Close())
}

func (b *bundle) install(home string) (string, error) {
	if !filepath.IsAbs(home) {
		return "", ErrUnavailable
	}
	base := home
	for _, part := range []string{"Programs", "AirPane", "QuietShift", b.id} {
		base = filepath.Join(base, part)
		if err := os.Mkdir(base, 0700); err != nil && !os.IsExist(err) {
			return "", err
		}
		if !regular(base, true) {
			return "", ErrUnavailable
		}
	}
	root := filepath.Join(base, "qs-bridge")
	if b.verify(root) == nil {
		return root, nil
	}
	dir, err := os.MkdirTemp(base, ".install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	for _, entry := range b.files {
		if err := unpack(dir, entry); err != nil {
			return "", err
		}
	}
	if err := b.verify(dir); err != nil {
		return "", err
	}
	if _, err = os.Lstat(root); err == nil {
		// Do not follow a junction or delete unknown user files.
		if !regular(root, true) {
			return "", ErrUnavailable
		}
		if err = os.Rename(root, dir+".damaged"); err != nil {
			return "", err
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err = os.Rename(dir, root); err != nil {
		return "", err
	}
	return root, nil
}

func installed() (string, error) {
	if winapi.IsCurrentProcessElevated() && winapi.CheckOrdinaryAccess() != nil {
		return "", ErrUnavailable
	}
	b, err := embedded()
	if err != nil {
		return "", ErrUnavailable
	}
	var root string
	err = winapi.AsOrdinary(func() error {
		home, e := os.UserCacheDir()
		if e != nil {
			return e
		}
		root, e = b.install(home)
		return e
	})
	if err != nil {
		return "", ErrUnavailable
	}
	return root, nil
}
