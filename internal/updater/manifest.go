//go:build windows

package updater

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"airpane"
)

// Compatible with QuietShift Auto native/1. AirPane intentionally accepts only
// one entry. No manifest string can select a path, host or executable name.
const (
	minBlock    = 128 << 10
	maxBlock    = 1 << 20
	maxManifest = 16 << 20
	maxImage    = 256 << 20
	application = "app.hukerr.airpane"
)

var (
	errSignature = errors.New("SIGNATURE")
	errIdentity  = errors.New("IDENTITY")
	errIntegrity = errors.New("INTEGRITY")
	errRejected  = errors.New("REJECTED")
	errBusy      = errors.New("LOCK")
	errHealth    = errors.New("HEALTH")
)

type channel struct {
	key  ed25519.PublicKey
	base string
}

func trustedChannel() (channel, error) {
	var c struct{ Format, ID, Kind, Mode, Target, Repository, URL, PublicKey, SDK string }
	if json.Unmarshal([]byte(airpane.QuietShiftConfig), &c) != nil ||
		c.Format != "quietshift/auto/1" || c.ID != application || c.Kind != "tauri" || c.Mode != "standard" ||
		c.SDK != "compatible" || c.Target != "win32-x64" || c.Repository != "Hukerr/airpane" ||
		c.URL != "https://raw.githubusercontent.com/"+c.Repository+"/quietshift-updates/latest.qsu" {
		return channel{}, errIdentity
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" {
		return channel{}, errIdentity
	}
	block, tail := pem.Decode([]byte(c.PublicKey))
	if block == nil || block.Type != "PUBLIC KEY" || len(tail) != 0 {
		return channel{}, errIdentity
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	key, ok := k.(ed25519.PublicKey)
	if err != nil || !ok {
		return channel{}, errIdentity
	}
	return channel{key, strings.TrimSuffix(c.URL, "latest.qsu")}, nil
}

func releaseNumber(s string) int64 {
	nums := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(nums) != 3 {
		return 0
	}
	var n int64
	for i, p := range nums {
		v, err := strconv.ParseInt(p, 10, 32)
		if err != nil || v < 0 || v >= 1000000 || i == 0 && v >= 10000 || strconv.FormatInt(v, 10) != p {
			return 0
		}
		n = n*1000000 + v
	}
	if n >= 1<<53-1 {
		return 0
	}
	return n + 1
}
func versionName(n int64) string {
	n--
	return fmt.Sprintf("%d.%d.%d", n/1e12, n/1e6%1e6, n%1e6)
}
func sha(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }
func validDigest(h string) bool {
	if len(h) != 64 || h != strings.ToLower(h) {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}

type part struct {
	size int
	hash string
}
type imageSpec struct {
	serial int64
	hash   string
	size   int64
	blocks []part
}

func (c channel) signedBody(raw []byte) (int64, []byte, error) {
	if len(raw) <= ed25519.SignatureSize || len(raw) > maxManifest || len(c.key) != ed25519.PublicKeySize ||
		!ed25519.Verify(c.key, raw[64:], raw[:64]) {
		return 0, nil, errSignature
	}
	payload, ok := bytes.CutPrefix(raw[64:], []byte("quietshift/1\n"+application+"\n"))
	if !ok {
		return 0, nil, errIdentity
	}
	header, body, ok := bytes.Cut(payload, []byte{'\n'})
	n, err := strconv.ParseInt(string(header), 10, 64)
	if !ok || err != nil || n <= 0 || n >= 1<<53 || strconv.FormatInt(n, 10) != string(header) || len(body) > maxManifest-256 || !utf8.Valid(body) {
		return 0, nil, errIdentity
	}
	return n, body, nil
}

type nativeImage struct {
	Format, Framework, Entry, OS, Arch string
	Version, Origin                    int64
	Entries                            [][]json.RawMessage
}

func (d nativeImage) valid(n int64, count int) bool {
	return d.Version == n && d.Origin == n && d.Format == "quietshift/native/1" &&
		d.Framework == "tauri" && d.Entry == TargetAsset && d.OS == "win32" && d.Arch == "x64" && len(d.Entries) == count
}

func strictJSON(body []byte, dst any) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	return json.Valid(body) && dec.Decode(dst) == nil
}

func (c channel) decode(raw []byte) (imageSpec, error) {
	n, body, err := c.signedBody(raw)
	if err != nil {
		return imageSpec{}, err
	}
	var doc nativeImage
	if !strictJSON(body, &doc) || !doc.valid(n, 1) {
		return imageSpec{}, errIdentity
	}
	return parseEntry(doc.Entries[0], TargetAsset, n, 1<<20)
}

func parseEntry(row []json.RawMessage, expected string, n, minimum int64) (imageSpec, error) {
	var empty imageSpec
	if len(row) != 2 {
		return empty, errIdentity
	}
	var name string
	var file struct {
		Size   int64
		SHA256 string
		Blocks [][]json.RawMessage
	}
	if json.Unmarshal(row[0], &name) != nil || name != expected ||
		!strictJSON(row[1], &file) || file.Size < minimum || file.Size > maxImage ||
		!validDigest(file.SHA256) || len(file.Blocks) == 0 || len(file.Blocks) > 16384 {
		return empty, errIdentity
	}
	img := imageSpec{serial: n, size: file.Size, hash: file.SHA256}
	seen := make(map[string]int)
	var sum int64
	for i, row := range file.Blocks {
		var b part
		if len(row) != 2 || json.Unmarshal(row[0], &b.size) != nil || json.Unmarshal(row[1], &b.hash) != nil ||
			b.size < 1 || b.size > maxBlock || i < len(file.Blocks)-1 && b.size < minBlock || !validDigest(b.hash) ||
			seen[b.hash] != 0 && seen[b.hash] != b.size {
			return empty, errIntegrity
		}
		seen[b.hash] = b.size
		img.blocks = append(img.blocks, b)
		sum += int64(b.size)
	}
	if sum != file.Size {
		return empty, errIntegrity
	}
	return img, nil
}
