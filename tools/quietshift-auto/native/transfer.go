package quietshift

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Source receives only the two fixed pointer names or blocks/<sha256>.qsb.
// A partial response begins at offset. A full response may restart at zero.
type Source func(ctx context.Context, name string, offset, size int64) (io.ReadCloser, int64, error)

// HTTPS uses the original latest.qsu URL. The caller may provide an application
// transport with its own TLS roots. Redirects and content transforms are forbidden.
func HTTPS(latest string, transport http.RoundTripper) (Source, error) {
	u, e := url.Parse(latest)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || !strings.HasSuffix(u.Path, "/latest.qsu") {
		return nil, ErrManifest
	}
	base := strings.TrimSuffix(u.String(), "latest.qsu")
	client := &http.Client{Transport: transport, Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context, name string, offset, size int64) (io.ReadCloser, int64, error) {
		hash := strings.TrimSuffix(strings.TrimPrefix(name, "blocks/"), ".qsb")
		if name != "latest.qsu" && name != "components.qsu" && (!componentDigest.MatchString(hash) || name != "blocks/"+hash+".qsb") {
			return nil, 0, ErrManifest
		}
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, base+name, nil)
		if e != nil {
			return nil, 0, e
		}
		req.Header.Set("Accept-Encoding", "identity")
		if offset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		}
		r, e := client.Do(req)
		if e != nil {
			return nil, 0, e
		}
		cr := r.Header.Get("Content-Range")
		statusOK := r.StatusCode == 200 && cr == ""
		start := int64(0)
		if offset > 0 && r.StatusCode == 206 && cr == fmt.Sprintf("bytes %d-%d/%d", offset, size-1, size) {
			start = offset
			statusOK = true
		}
		enc := r.Header.Get("Content-Encoding")
		if !statusOK || r.Uncompressed || len(r.Header.Values("Content-Range")) > 1 || len(r.Header.Values("Content-Encoding")) > 1 ||
			enc != "" && !strings.EqualFold(enc, "identity") || r.ContentLength > 16<<20 || size > 0 && r.ContentLength >= 0 && r.ContentLength != size-start {
			r.Body.Close()
			return nil, 0, ErrIntegrity
		}
		return r.Body, start, nil
	}, nil
}

func readManifest(ctx context.Context, src Source, name string) ([]byte, error) {
	if src == nil {
		return nil, ErrManifest
	}
	stream, offset, e := src(ctx, name, 0, 0)
	if e != nil {
		return nil, e
	}
	defer stream.Close()
	data, e := io.ReadAll(io.LimitReader(stream, 16<<20+1))
	if e != nil {
		return nil, e
	}
	if offset != 0 || len(data) > 16<<20 {
		return nil, ErrManifest
	}
	return data, nil
}

// OfferComponents refuses a mixed response from independently cached pointers.
func (t Trust) OfferComponents(ctx context.Context, src Source, paired bool) (*ComponentSet, error) {
	group, e := readManifest(ctx, src, "components.qsu")
	if e != nil {
		return nil, e
	}
	if !paired {
		return t.VerifyComponents(group)
	}
	latest, e := readManifest(ctx, src, "latest.qsu")
	if e != nil {
		return nil, e
	}
	return t.VerifyPair(group, latest)
}

// TransferStats counts unique block bytes, not logical mirror paths.
type TransferStats struct{ Downloaded, Reused int64 }

func directory(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return ErrIntegrity
	}
	real, e := filepath.EvalSymlinks(dir)
	if e != nil || real != dir {
		return ErrIntegrity
	}
	st, e := os.Lstat(dir)
	if e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return ErrIntegrity
	}
	return nil
}
func regular(name string) (*os.File, error) {
	if e := directory(filepath.Dir(name)); e != nil {
		return nil, e
	}
	st, e := os.Lstat(name)
	if e != nil {
		return nil, e
	}
	if !st.Mode().IsRegular() {
		return nil, ErrIntegrity
	}
	f, e := os.Open(name)
	if e != nil {
		return nil, e
	}
	info, e := f.Stat()
	if e != nil || !os.SameFile(st, info) || !singleLink(f, info) {
		f.Close()
		return nil, ErrIntegrity
	}
	return f, nil
}
func readLocal(name string, max int64) ([]byte, error) {
	f, e := regular(name)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, max+1))
	if int64(len(data)) > max {
		return nil, ErrIntegrity
	}
	return data, e
}
func atomicFile(name string, mode os.FileMode, write func(*os.File) error) error {
	dir := filepath.Dir(name)
	if e := directory(dir); e != nil {
		return e
	}
	f, e := os.CreateTemp(dir, ".qs-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(mode); e == nil {
		e = write(f)
	}
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	return renameFile(f.Name(), name)
}
func persist(name string, data []byte) error {
	return atomicFile(name, 0600, func(out *os.File) error { _, e := out.Write(data); return e })
}
func whole(name string) (string, error) {
	f, e := regular(name)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(f, 2<<30+1))
	if e != nil || n > 2<<30 {
		return "", ErrIntegrity
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func copyVerified(src, dst, hash string) error {
	f, e := regular(src)
	if e != nil {
		return e
	}
	defer f.Close()
	return atomicFile(dst, 0700, func(out *os.File) error {
		h := sha256.New()
		n, e := io.Copy(io.MultiWriter(h, out), io.LimitReader(f, 2<<30+1))
		if e != nil || n > 2<<30 || hex.EncodeToString(h.Sum(nil)) != hash {
			return ErrIntegrity
		}
		return nil
	})
}
func gearTable() [256]uint32 {
	var table [256]uint32
	for i := range table {
		h := sha256.Sum256([]byte(fmt.Sprintf("quietshift/gear/1/%d", i)))
		table[i] = binary.LittleEndian.Uint32(h[:4])
	}
	return table
}

var gear = gearTable()

// The same boundary rule as sdk/quietshift-native/shared/blocks.cjs.
// Reuse is authorized only by the next signed descriptor.
func seed(ctx context.Context, name, dir string, want map[string]int) error {
	f, e := regular(name)
	if e != nil {
		return e
	}
	defer f.Close()
	buf := make([]byte, 1<<20)
	for off := int64(0); ; {
		if e = ctx.Err(); e != nil {
			return e
		}
		n, err := f.ReadAt(buf, off)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n == 0 {
			return nil
		}
		var roll uint32
		for i := (128 << 10) - 32; i < n; i++ {
			roll = roll<<1 + gear[buf[i]]
			if i+1 >= 128<<10 && roll&0x3ffff == 0 {
				n = i + 1
				break
			}
		}
		hash := sum(buf[:n])
		if want[hash] == n {
			if e = persist(filepath.Join(dir, hash+".qsb"), buf[:n]); e != nil {
				return e
			}
			delete(want, hash)
		}
		off += int64(n)
	}
}
func getBlock(dir string, b Block) ([]byte, error) {
	data, e := readLocal(filepath.Join(dir, b.SHA256+".qsb"), int64(b.Size))
	if e != nil || len(data) != b.Size || sum(data) != b.SHA256 {
		return nil, ErrIntegrity
	}
	return data, nil
}

func receiveBlock(ctx context.Context, dir string, b Block, src Source, stats *TransferStats) error {
	if _, e := getBlock(dir, b); e == nil {
		stats.Reused += int64(b.Size)
		return nil
	}
	name := filepath.Join(dir, b.SHA256+".qsb")
	partial := name + ".part"
	prefix, e := readLocal(partial, int64(b.Size))
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	if len(prefix) >= b.Size {
		prefix = nil
	}
	start := int64(len(prefix))
	r, off, e := src(ctx, "blocks/"+b.SHA256+".qsb", start, int64(b.Size))
	if e != nil {
		return e
	}
	defer r.Close()
	if off == 0 {
		prefix = nil
	} else if start != off {
		return ErrIntegrity
	}
	data, err := io.ReadAll(io.LimitReader(r, int64(b.Size)+1-off))
	stats.Downloaded += int64(len(data))
	buf := append(prefix, data...)
	if len(buf) < b.Size && len(buf) > 0 {
		if e = persist(partial, buf); e != nil {
			return e
		}
		return io.ErrUnexpectedEOF
	}
	if err != nil || len(buf) != b.Size || sum(buf) != b.SHA256 {
		_ = os.Remove(partial)
		return ErrIntegrity
	}
	if e = persist(name, buf); e != nil {
		return e
	}
	_ = os.Remove(partial)
	stats.Reused += off
	return nil
}
func (s *ComponentSet) assemble(name, blocks string, out io.Writer) error {
	f, ok := s.files[name]
	if !ok {
		return ErrIntegrity
	}
	h := sha256.New()
	for _, b := range f.Blocks {
		data, e := getBlock(blocks, b)
		if e != nil {
			return e
		}
		h.Write(data)
		n, e := out.Write(data)
		if e != nil {
			return e
		}
		if n != len(data) {
			return io.ErrShortWrite
		}
	}
	if hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return ErrIntegrity
	}
	return nil
}
