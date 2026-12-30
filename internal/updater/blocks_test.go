//go:build windows

package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// Use the straightforward byte-at-a-time reference, independently of the
// rolling window, skipped prefix and buffer boundaries in localParts.
func referenceParts(data []byte) map[string]int64 {
	var gear [256]uint32
	for i := range gear {
		sum := sha256.Sum256([]byte("quietshift/gear/1/" + strconv.Itoa(i)))
		gear[i] = binary.LittleEndian.Uint32(sum[:])
	}
	found := make(map[string]int64)
	var roll uint32
	start := 0
	for i, v := range data {
		roll = roll<<1 + gear[v]
		size := i + 1 - start
		if i+1 == len(data) || size == maxBlock || size >= minBlock && roll&0x3ffff == 0 {
			found[sha(data[start:i+1])] = int64(start)
			start, roll = i+1, 0
		}
	}
	return found
}

type sequentialParts struct {
	*bytes.Reader
	next int64
	t    *testing.T
}

func (r *sequentialParts) ReadAt(dst []byte, offset int64) (int, error) {
	if offset != r.next {
		r.t.Fatalf("unexpected read at %d after %d bytes", offset, r.next)
	}
	n, err := r.Reader.ReadAt(dst, offset)
	r.next += int64(n)
	return n, err
}

func TestQuietShiftSequentialParts(t *testing.T) {
	data := make([]byte, 6*maxBlock+89)
	rand.New(rand.NewSource(63)).Read(data)
	buf := make([]byte, maxBlock)
	check := func(data []byte) {
		t.Helper()
		r := &sequentialParts{Reader: bytes.NewReader(data), t: t}
		got := localParts(r, buf)
		if r.next != int64(len(data)) || !maps.Equal(got, referenceParts(data)) {
			t.Fatalf("unexpected cut points for %d bytes, read %d", len(data), r.next)
		}
	}
	for _, n := range []int{0, 1, minBlock - 1, minBlock, minBlock + 1, maxBlock - 1, maxBlock, maxBlock + 1, 2 * maxBlock, len(data)} {
		check(data[:n])
	}
	clear(data)
	check(data)
}

type finalRead struct {
	payload []byte
	err     error
}

func (r *finalRead) Read(p []byte) (int, error) {
	n := copy(p, r.payload)
	r.payload = r.payload[n:]
	if len(r.payload) > 0 {
		return n, nil
	}
	err := r.err
	r.err = io.EOF
	return n, err
}

func TestQuietShiftBoundedBlockReads(t *testing.T) {
	const name = "blocks/test.qsb"
	for _, tc := range []struct {
		name   string
		length int64
		body   string
		final  error
		ok     bool
	}{
		{"exact", 4, "abcd", io.EOF, true},
		{"chunked", -1, "abcd", nil, true},
		{"extra", -1, "abcde", io.EOF, false},
		{"short", -1, "abc", io.EOF, false},
		{"wrong-size", 3, "abcd", io.EOF, false},
		{"transport-error", 4, "abcd", io.ErrUnexpectedEOF, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: etagTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, ContentLength: tc.length, Body: io.NopCloser(&finalRead{[]byte(tc.body), tc.final})}, nil
			})}
			src := (channel{base: "https://channel.invalid/"}).httpSource(client)
			buf := []byte("xxxx")
			got, err := src(t.Context(), name, buf)
			if tc.ok != (err == nil) || tc.ok && (string(got) != "abcd" || &buf[0] != &got[0]) {
				t.Fatalf("got %q, err %v", got, err)
			}
		})
	}
}

func TestQuietShiftBlockReuseIntegrity(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.exe")
	parts := []part{{size: 4, hash: sha([]byte("prev"))}, {size: 4, hash: sha([]byte("next"))}}
	cache := filepath.Join(dir, "blocks")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{old: "prev", filepath.Join(cache, parts[1].hash+".qsb"): "bad!"} {
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	src := func(ctx context.Context, name string, block []byte) ([]byte, error) {
		if name != "blocks/"+parts[1].hash+".qsb" || len(block) != 4 {
			t.Fatalf("unexpected source read %q", name)
		}
		calls++
		copy(block, "bad!")
		return block, nil
	}
	var count transferCount
	_, err := assemble(t.Context(), src, old, dir, imageSpec{size: 8, hash: sha([]byte("prevnext")), blocks: parts}, func(n transferCount) { count = n })
	if !errors.Is(err, errIntegrity) || calls != 1 || count.Reused != 4 || count.Downloaded != 0 {
		t.Fatal(err, calls, count)
	}
	if leftovers, err := filepath.Glob(filepath.Join(dir, "candidate-*")); err != nil || len(leftovers) != 0 {
		t.Fatal(leftovers, err)
	}
}
