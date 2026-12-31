// Command packbridge embeds deterministic hashes for checking the installed
// runtime without inflating its executable on every SDK invocation.
package main

import (
	"archive/zip"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

func main() {
	if len(os.Args) != 3 {
		panic("usage: packbridge <qs-bridge> <archive>")
	}
	f, err := os.Create(os.Args[2])
	if err != nil {
		panic(err)
	}
	z := zip.NewWriter(f)
	// The publisher locates the embedded archive in the verified release PE.
	if err = z.SetComment("AirPane-QuietShift-Bridge-v1"); err != nil {
		panic(err)
	}
	root := os.DirFS(os.Args[1])
	err = fs.WalkDir(root, ".", func(name string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		if !de.Type().IsRegular() {
			return fmt.Errorf("not a regular file: %s", name)
		}
		src, err := root.Open(name)
		if err != nil {
			return err
		}
		defer src.Close()
		h := sha256.New()
		if _, err = io.Copy(h, src); err != nil {
			return err
		}
		if _, err = src.(io.Seeker).Seek(0, 0); err != nil {
			return err
		}
		out, err := z.CreateHeader(&zip.FileHeader{Name: filepath.ToSlash(name), Method: zip.Deflate, Comment: fmt.Sprintf("%x", h.Sum(nil))})
		if err != nil {
			return err
		}
		_, err = io.Copy(out, src)
		return err
	})
	if err != nil {
		panic(err)
	}
	if err = z.Close(); err != nil {
		panic(err)
	}
	if err = f.Close(); err != nil {
		panic(err)
	}
}
