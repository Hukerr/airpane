//go:build windows

package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"airpane"
	"airpane/internal/protocol"
	"airpane/internal/qsbridge"
	"airpane/internal/qsnative"
	"airpane/internal/winapi"
)

// AirPane uses the component protocol to verify a portable, self-contained
// deployment. Only the signed application image is downloaded and switched.
// Neither a filename nor a role from the feed ever becomes a command.
const componentFile = "components.qsu"
const archiveName = "qs-bridge.zip"

type component struct {
	ID, Role, Version, Scope string
	Files                    []string
	Requires                 map[string]string
}
type componentDocument struct {
	Format, Launch string
	Components     []component
	Authorization  json.RawMessage
	Image          nativeImage
}
type componentSet struct {
	raw       []byte
	files     map[string]imageSpec
	sdk, node string
	native    *qsnative.Set
}

func componentTrust(c channel) (qsnative.Trust, error) {
	if len(c.key) != ed25519.PublicKeySize {
		return qsnative.Trust{}, errIdentity
	}
	der, err := x509.MarshalPKIXPublicKey(c.key)
	if err != nil {
		return qsnative.Trust{}, err
	}
	return qsnative.NewTrust(application, string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
}

func tagNumber(s string) int64 {
	if !strings.HasPrefix(s, "v") {
		return 0
	}
	return releaseNumber(s)
}

func (c channel) decodeSet(raw, latest []byte, app imageSpec) (*componentSet, error) {
	serial, body, err := c.signedBody(raw)
	if err != nil {
		return nil, err
	}
	var doc componentDocument
	if !strictJSON(body, &doc) || doc.Format != "quietshift/components/1" || doc.Launch != "app" ||
		serial != app.serial || !doc.Image.valid(serial, 9) || len(doc.Components) != 6 {
		return nil, errIdentity
	}
	expected := []component{
		{Scope: "user", ID: "airpane", Role: "app", Files: []string{TargetAsset}, Requires: map[string]string{"bridge": "v1.5.2", "host": "v1.5.2"}},
		{Scope: "user", ID: "bridge", Role: "resource", Files: []string{archiveName}, Requires: map[string]string{"sdk": "v" + qsbridge.BundledVersion, "node": "v" + qsbridge.NodeVersion}},
		{Scope: "user", ID: "sdk", Role: "sdk", Files: []string{"package.json", "start.cjs", "bootstrap/trust.json"}, Requires: map[string]string{"node": "v" + qsbridge.NodeVersion}},
		{Scope: "user", ID: "node", Role: "runtime", Files: []string{"runtime/node.exe", "runtime/LICENSE"}},
		{Scope: "machine", ID: "host", Role: "admin", Files: []string{machineHost}},
		{Scope: "machine", ID: "standby", Role: "service", Files: []string{machineStandby}},
	}
	versions := map[string]int64{}
	set := &componentSet{raw: raw, files: map[string]imageSpec{}, sdk: doc.Components[2].Version, node: doc.Components[3].Version}
	for i, item := range doc.Components {
		want := expected[i]
		n := tagNumber(item.Version)
		if item.ID != want.ID || item.Role != want.Role || item.Scope != want.Scope || n == 0 || ((i < 2 || i >= 4) && n != serial) ||
			!slices.Equal(item.Files, want.Files) || item.Requires == nil || len(item.Requires) != len(want.Requires) {
			return nil, errIdentity
		}
		versions[item.ID] = n
		for _, name := range want.Files {
			spec, err := parseEntry(doc.Image.Entries[len(set.files)], name, serial, 1)
			if err != nil {
				return nil, err
			}
			set.files[name] = spec
		}
	}
	for i, item := range doc.Components {
		for id, minimum := range expected[i].Requires {
			required := tagNumber(item.Requires[id])
			if required < tagNumber(minimum) || versions[id] < required {
				return nil, errIdentity
			}
		}
	}
	if versions["sdk"] < releaseNumber(qsbridge.BundledVersion) || versions["node"] < releaseNumber(qsbridge.NodeVersion) {
		return nil, errRejected
	}
	for _, name := range []string{TargetAsset, machineHost, machineStandby} {
		peer := set.files[name]
		if peer.size != app.size || peer.hash != app.hash || !slices.Equal(peer.blocks, app.blocks) {
			return nil, errIntegrity
		}
	}
	if !c.authorized(doc.Authorization, app) {
		return nil, errSignature
	}
	// Enforce the same pair in the generated Go adapter even when a
	// supervisor or protected role must verify offline without a JS child.
	trust, e := componentTrust(c)
	if e != nil {
		return nil, errIdentity
	}
	verified, e := trust.VerifyPair(raw, latest)
	if e != nil || verified.Digest() != sha(raw) || verified.Version() != uint64(serial) || verified.Entry() != TargetAsset || verified.Catalog() == "" {
		return nil, errIntegrity
	}
	pins := make(map[string]qsnative.Requirement, len(expected))
	for _, item := range expected {
		min := "v" + versionName(serial)
		switch item.ID {
		case "sdk":
			min = "v" + qsbridge.BundledVersion
		case "node":
			min = "v" + qsbridge.NodeVersion
		}
		pins[item.ID] = qsnative.Requirement{Role: item.Role, Scope: item.Scope, Minimum: min, SameImage: item.Scope == "machine"}
	}
	if err := verified.Require(pins); err != nil {
		return nil, errRejected
	}
	set.native = verified
	return set, nil
}

const machineHost = "protected/AirPane.exe"
const machineStandby = "protected/AirPaneStandby.exe"

// Reconstruct the official protected/1 domain using fixed role names,
// never paths supplied by a manifest or by the ordinary Node child.
func (c channel) authorized(encoded json.RawMessage, app imageSpec) bool {
	var s string
	if json.Unmarshal(encoded, &s) != nil || len(s) != 88 {
		return false
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(sig) != ed25519.SignatureSize || len(c.key) != ed25519.PublicKeySize {
		return false
	}
	type file struct {
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
		Exec   bool   `json:"exec"`
	}
	body, _ := json.Marshal([]file{{machineHost, app.size, app.hash, true}, {machineStandby, app.size, app.hash, true}})
	message := fmt.Sprintf("quietshift/protected/1\n%s\nwin32-x64\n%d\n%s", application, app.serial, body)
	return ed25519.Verify(c.key, []byte(message), sig)
}

// Only accept a second signature for the exact single-file pointer; a CDN
// serving two generations will simply be retried on the next check.
func (u *Upgrade) resolveSet(ctx context.Context, c channel, src sourceFunc) error {
	raw, err := src(ctx, componentFile, nil)
	if err != nil {
		return err
	}
	set, err := c.decodeSet(raw, u.raw, u.img)
	if err != nil {
		return err
	}
	file := filepath.Join(u.dir, "highest.components.qsu")
	prior, err := readSmall(file, maxManifest)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil {
		n, _, err := c.signedBody(prior)
		if err != nil {
			return err
		}
		if n > u.img.serial {
			return errRejected
		}
		if n == u.img.serial && !bytes.Equal(prior, raw) {
			return errIntegrity
		}
	}
	if len(prior) > 0 {
		trust, e := componentTrust(c)
		if e != nil {
			return errIdentity
		}
		old, e := trust.VerifyComponents(prior)
		if e != nil {
			return errSignature
		}
		if _, e = qsnative.Compare(old, set.native); e != nil {
			return errRejected
		}
	}
	if err := qsbridge.VerifySet(ctx, raw, prior, application, set.native); err != nil {
		return err
	}
	if err := u.remember(c); err != nil {
		return err
	}
	if !bytes.Equal(prior, raw) {
		if err := commitFile(file, raw); err != nil {
			return err
		}
	}
	u.set = set
	return nil
}

// A streaming scan avoids a second 60 MiB PE allocation. Only a complete
// signed ZIP ending at the packer's EOCD comment can be selected.
func findArchive(f *os.File, size int64, count int64) (*io.SectionReader, error) {
	marker := []byte("AirPane-QuietShift-Bridge-v1")
	if count <= int64(len(marker)) || count >= size {
		return nil, errIntegrity
	}
	buf := make([]byte, 128<<10)
	for start := count - int64(len(marker)); start < size; {
		n, err := f.ReadAt(buf, start)
		if err != nil && err != io.EOF {
			return nil, err
		}
		if i := bytes.Index(buf[:n], marker); i >= 0 {
			offset := start + int64(i+len(marker)) - count
			r := io.NewSectionReader(f, offset, count)
			var sig [4]byte
			if _, err := r.ReadAt(sig[:], 0); err == nil && string(sig[:]) == "PK\x03\x04" {
				return r, nil
			}
			start += int64(i + 1)
		} else {
			if n < len(marker) {
				break
			}
			start += int64(n - len(marker) + 1)
		}
	}
	return nil, errIntegrity
}

func verifyContent(r io.Reader, spec imageSpec, scratch []byte) error {
	h := sha256.New()
	for _, p := range spec.blocks {
		b := scratch[:p.size]
		if _, err := io.ReadFull(r, b); err != nil || sha(b) != p.hash {
			return errIntegrity
		}
		h.Write(b)
	}
	var one [1]byte
	if n, err := r.Read(one[:]); n != 0 || err != io.EOF || hex.EncodeToString(h.Sum(nil)) != spec.hash {
		return errIntegrity
	}
	return nil
}

func (s *componentSet) checkEmbedded(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	spec := s.files[archiveName]
	r, err := findArchive(f, s.files[TargetAsset].size, spec.size)
	if err != nil {
		return err
	}
	scratch := make([]byte, maxBlock)
	if err = verifyContent(r, spec, scratch); err != nil {
		return err
	}
	z, err := zip.NewReader(r, spec.size)
	if err != nil || z.Comment != "AirPane-QuietShift-Bridge-v1" {
		return errIntegrity
	}
	seen := map[string]string{}
	for _, entry := range z.File {
		key := strings.ToLower(entry.Name)
		if seen[key] != "" {
			return errIntegrity
		}
		seen[key] = entry.Name
		file, ok := s.files[entry.Name]
		if !ok {
			continue
		}
		if entry.UncompressedSize64 != uint64(file.size) || entry.Comment != file.hash {
			return errIntegrity
		}
		stream, err := entry.Open()
		if err != nil {
			return errIntegrity
		}
		var meta bytes.Buffer
		var reader io.Reader = stream
		if entry.Name == "package.json" {
			if file.size > 64<<10 {
				stream.Close()
				return errIntegrity
			}
			reader = io.TeeReader(stream, &meta)
		}
		err = verifyContent(reader, file, scratch)
		stream.Close()
		if err != nil {
			return err
		}
		if entry.Name == "package.json" {
			var pkg struct{ Name, Version string }
			if json.Unmarshal(meta.Bytes(), &pkg) != nil || pkg.Name != "quietshift-auto" || "v"+pkg.Version != s.sdk {
				return errIdentity
			}
		}
	}
	for name := range s.files {
		if name != machineHost && name != machineStandby && name != TargetAsset && name != archiveName && seen[strings.ToLower(name)] != name {
			return errIntegrity
		}
	}
	return nil
}

// This receipt crosses only the inherited handoff pipe. Older supervisors
// have no receipt, but still require the new child's actual offline probe.
type componentReceipt struct{ Bridge, SDK, Node string }

// VerifyBundle uses the same offline health probe as a production trial.
// No download, launcher, task, credentials or service operations are involved.
func VerifyBundle() error {
	exe, err := os.Executable()
	if err != nil || winapi.IsCurrentProcessElevated() || !localFile(exe) {
		return os.ErrPermission
	}
	product, version := winapi.AppVersion(exe)
	if product != "AirPane" || version != protocol.Version || releaseBuild != protocol.Version {
		return errIdentity
	}
	if _, err = trustedChannel(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return qsbridge.Probe(ctx, application)
}

func (s *componentSet) receipt() *componentReceipt {
	return &componentReceipt{s.files[archiveName].hash, s.sdk, s.node}
}
func (r *componentReceipt) healthy(ctx context.Context) bool {
	if r != nil {
		h := sha256.New()
		_, _ = io.Copy(h, strings.NewReader(airpane.BridgeArchive))
		if r.Bridge != hex.EncodeToString(h.Sum(nil)) || r.SDK != "v"+qsbridge.BundledVersion || r.Node != "v"+qsbridge.NodeVersion {
			return false
		}
	}
	return qsbridge.Probe(ctx, application) == nil
}
