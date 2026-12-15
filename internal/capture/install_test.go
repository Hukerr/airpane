//go:build windows

package capture

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallArchive(t *testing.T) {
	var buf bytes.Buffer
	pkg := zip.NewWriter(&buf)
	entry, err := pkg.Create("build/bin/ffmpeg.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("fixture")); err != nil {
		t.Fatal(err)
	}
	if err := pkg.Close(); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "ffmpeg.exe")
	if err := installArchive(bytes.NewReader(buf.Bytes()), dest, "incorrect"); err == nil {
		t.Fatal("invalid checksum accepted")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("unverified binary was installed")
	}
	if err := installArchive(bytes.NewReader(buf.Bytes()), dest, fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "fixture" {
		t.Fatalf("wrong file: %v", err)
	}
}
