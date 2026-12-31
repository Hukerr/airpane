//go:build windows

package updater

import (
	"context"
	"crypto/sha256"
	"debug/pe"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"airpane/internal/winapi"
)

// A nil destination fetches the independently owned manifest. Blocks have
// an exact signed length and borrow the assembly buffer until the next read.
type sourceFunc func(ctx context.Context, name string, block []byte) ([]byte, error)
type httpFailure int

func (h httpFailure) Error() string { return fmt.Sprintf("HTTP %d", int(h)) }

func (c channel) source() sourceFunc {
	tr := winapi.NewInternetTransport()
	tr.DisableCompression = true
	cli := &http.Client{Transport: tr, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c.httpSource(cli)
}

// A conditional response saves bandwidth. Never treat a 304 as a trust
// decision: the cached bytes still go through both verifiers and staging.
func (c channel) httpSource(cli *http.Client) sourceFunc {
	var etag string
	var manifest []byte // accessed only by the serialized manifest request
	return func(ctx context.Context, name string, block []byte) ([]byte, error) {
		bound := maxManifest
		if block != nil {
			bound = len(block)
			if bound == 0 || bound > maxBlock || name == "latest.qsu" || name == componentFile {
				return nil, errIntegrity
			}
		} else if name != "latest.qsu" && name != componentFile {
			return nil, errIntegrity
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+name, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("User-Agent", "AirPane-QuietShift/1")
		if name == "latest.qsu" || name == componentFile {
			req.Header.Set("Cache-Control", "no-cache")
			if name == "latest.qsu" && etag != "" {
				req.Header.Set("If-None-Match", etag)
			}
		}
		res, err := cli.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if name == "latest.qsu" && res.StatusCode == http.StatusNotModified && etag != "" && len(manifest) > 0 && len(manifest) <= bound {
			return manifest, nil
		}
		if res.StatusCode != http.StatusOK {
			return nil, httpFailure(res.StatusCode)
		}
		enc := res.Header.Get("Content-Encoding")
		if res.ContentLength > int64(bound) || res.Header.Get("Content-Range") != "" || enc != "" && !strings.EqualFold(enc, "identity") {
			return nil, errIntegrity
		}
		if block != nil {
			if res.ContentLength >= 0 && res.ContentLength != int64(bound) {
				return nil, errIntegrity
			}
			return block, readBlock(res.Body, block)
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, int64(bound)+1))
		if err != nil {
			return nil, err
		}
		if len(data) > bound || res.ContentLength >= 0 && res.ContentLength != int64(len(data)) {
			return nil, errIntegrity
		}
		if name == "latest.qsu" {
			etag, manifest = "", nil
			if tag := res.Header.Get("ETag"); tag != "" && len(tag) <= 1024 {
				if _, err := c.decode(data); err == nil {
					etag, manifest = tag, data
				}
			}
		}
		return data, nil
	}
}

// No short blocks, extra bytes or late read errors, including chunked HTTP.
func readBlock(r io.Reader, dst []byte) error {
	// io.ReadFull hides an error returned alongside the last requested byte.
	// Keep it: the reader must actually signal a clean end of the block.
	var extra [1]byte
	for stalls := 0; stalls < 100; {
		p := dst
		if len(p) == 0 {
			p = extra[:]
		}
		n, err := r.Read(p)
		if n > len(dst) {
			return errIntegrity
		}
		dst = dst[n:]
		if err == io.EOF {
			if len(dst) != 0 {
				return errIntegrity
			}
			return nil
		}
		if err != nil {
			return err
		}
		if n == 0 {
			stalls++
		} else {
			stalls = 0
		}
	}
	return io.ErrNoProgress
}

func cachedBlock(path string, dst []byte) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() != int64(len(dst)) {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	return readBlock(f, dst) == nil
}

// Same cut points as Auto's frozen gear codec. Scan each byte at most
// once, retaining only the final incomplete block across sequential reads.
// Re-read and authenticate every reused range before writing it.
func localParts(f io.ReaderAt, buf []byte) map[string]int64 {
	found := make(map[string]int64)
	var gear [256]uint32
	for i := range gear {
		h := sha256.Sum256([]byte("quietshift/gear/1/" + strconv.Itoa(i)))
		gear[i] = binary.LittleEndian.Uint32(h[:])
	}
	var offset int64
	var roll uint32
	tail := 0
	for offset+int64(tail) < maxImage {
		start := offset + int64(tail)
		n, err := f.ReadAt(buf[tail:min(maxBlock, maxImage-offset)], start)
		if err != nil && err != io.EOF {
			break
		}
		final := err == io.EOF || start+int64(n) == maxImage
		data := buf[:tail+n]
		for len(data) > 0 {
			end := 0
			for i := max(tail, minBlock-32); i < len(data); i++ {
				roll = roll<<1 + gear[data[i]]
				if i+1 >= minBlock && roll&0x3ffff == 0 {
					end = i + 1
					break
				}
			}
			if end == 0 {
				if !final && len(data) < maxBlock {
					break
				}
				end = len(data)
			}
			found[sha(data[:end])] = offset
			offset += int64(end)
			data, tail, roll = data[end:], 0, 0
		}
		if n == 0 || err == io.EOF {
			break
		}
		tail = copy(buf, data)
	}
	return found
}

func safeDir(dir string) error {
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errIntegrity
	}
	return nil
}

func readSmall(path string, limit int) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > int64(limit) {
		return nil, errIntegrity
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err == nil && int64(len(b)) != st.Size() {
		err = errIntegrity
	}
	return b, err
}

func commitFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".qs-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

type transferCount struct{ Downloaded, Reused int64 }

func (c transferCount) total() int64 { return c.Downloaded + c.Reused }

func assemble(ctx context.Context, src sourceFunc, exe, dir string, img imageSpec, progress func(transferCount)) (string, error) {
	cache := filepath.Join(dir, "blocks")
	if err := safeDir(cache); err != nil {
		return "", err
	}
	wanted := make(map[string]bool)
	for _, b := range img.blocks {
		wanted[b.hash+".qsb"] = true
	}
	// Prune only content-addressed files owned by this cache.
	files, _ := os.ReadDir(cache)
	for _, file := range files {
		name := file.Name()
		if !wanted[name] && file.Type().IsRegular() && strings.HasSuffix(name, ".qsb") && validDigest(strings.TrimSuffix(name, ".qsb")) {
			_ = os.Remove(filepath.Join(cache, name))
		}
	}
	old, err := os.Open(exe)
	if err != nil {
		return "", err
	}
	defer old.Close()
	buf := make([]byte, maxBlock)
	found := localParts(old, buf)
	f, err := os.CreateTemp(dir, "candidate-*.tmp")
	if err != nil {
		return "", err
	}
	complete := false
	defer func() {
		f.Close()
		if !complete {
			os.Remove(f.Name())
		}
	}()
	h := sha256.New()
	var counts transferCount
	for _, b := range img.blocks {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var data []byte
		if off, ok := found[b.hash]; ok {
			if _, err := old.ReadAt(buf[:b.size], off); err == nil && sha(buf[:b.size]) == b.hash {
				data = buf[:b.size]
			}
		}
		name := b.hash + ".qsb"
		file := filepath.Join(cache, name)
		if data == nil && cachedBlock(file, buf[:b.size]) && sha(buf[:b.size]) == b.hash {
			data = buf[:b.size]
		}
		if data != nil {
			counts.Reused += int64(len(data))
		} else {
			data, err = src(ctx, "blocks/"+name, buf[:b.size])
			if err != nil {
				return "", err
			}
			if len(data) != b.size || sha(data) != b.hash {
				return "", errIntegrity
			}
			if err := commitFile(file, data); err != nil {
				return "", err
			}
			counts.Downloaded += int64(len(data))
		}
		if _, err = f.Write(data); err != nil {
			return "", err
		}
		h.Write(data)
		progress(counts)
	}
	if counts.total() != img.size || hex.EncodeToString(h.Sum(nil)) != img.hash {
		return "", errIntegrity
	}
	if err = f.Sync(); err != nil {
		return "", err
	}
	if err = f.Close(); err != nil {
		return "", err
	}
	if err = validateImage(f.Name(), img); err != nil {
		return "", err
	}
	complete = true
	return f.Name(), nil
}

func fileHash(path string) (string, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || st.Size() > maxImage {
		return "", errIntegrity
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxImage+1))
	if err != nil {
		return "", err
	}
	if n != st.Size() {
		return "", errIntegrity
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func validateImage(path string, img imageSpec) error {
	sum, err := fileHash(path)
	if err != nil {
		return err
	}
	if sum != img.hash {
		return errIntegrity
	}
	// Keep the original MZ/size/digest check and validate the actual
	// executable architecture, not just the signed manifest's OS fields.
	digest, err := hex.DecodeString(sum)
	if err != nil || verifyPEAndHash(path, img.hash, digest) != nil {
		return errIntegrity
	}
	exe, err := pe.Open(path)
	if err != nil {
		return errIdentity
	}
	defer exe.Close()
	if _, ok := exe.OptionalHeader.(*pe.OptionalHeader64); !ok || exe.Machine != pe.IMAGE_FILE_MACHINE_AMD64 ||
		exe.Characteristics&pe.IMAGE_FILE_DLL != 0 || exe.Characteristics&pe.IMAGE_FILE_EXECUTABLE_IMAGE == 0 {
		return errIdentity
	}
	product, v := winapi.AppVersion(path)
	if product != "AirPane" || v != versionName(img.serial) {
		return errIdentity
	}
	return nil
}
