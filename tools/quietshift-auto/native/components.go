// Offline QuietShift components/1 validation. No process, network or cache is
// involved. The installation supplies the application ID and its pinned key.
package quietshift

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

var (
	ErrManifest      = errors.New("invalid QuietShift component manifest")
	ErrSignature     = errors.New("untrusted QuietShift signature or identity")
	ErrAuthorization = errors.New("invalid protected component authorization")
	ErrDependency    = errors.New("unsatisfied component dependency")
	ErrRevision      = errors.New("component downgrade, rewrite or scope change")
	ErrIntegrity     = errors.New("component file integrity failure")
	componentID      = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)
	projectID        = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)
	componentDigest  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	resourcePart     = regexp.MustCompile(`^[\pL\pN_-][\pL\pN_. -]*$`)
	protectedName    = regexp.MustCompile(`^[a-zA-Z0-9_.\/-]+$`)
	reservedPart     = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³])( *\.|$)|^(quietshift|node_modules)$`)
	localFile        = regexp.MustCompile(`(?i)(^|/)(device\.json|studio\.id|quietshift\.(auto|components|project)\.json)$|\.(key|pem|p12|pfx|env|qsb|qsu|qsapp|qsbak|studio\.json|session\.json|qsrelease|db|sqlite3?|p8|jks|keystore)$`)
)

// Trust cannot be inferred from a downloaded document.
type Trust struct {
	id, target string
	key        ed25519.PublicKey
}

func NewTrust(id, publicPEM string) (Trust, error) {
	block, rest := pem.Decode([]byte(publicPEM))
	osName := map[string]string{"windows": "win32", "linux": "linux", "darwin": "darwin"}[runtime.GOOS]
	arch := map[string]string{"amd64": "x64", "arm64": "arm64", "386": "ia32", "arm": "arm"}[runtime.GOARCH]
	if !projectID.MatchString(id) || strings.HasSuffix(id, ".") || block == nil || block.Type != "PUBLIC KEY" || len(bytes.TrimSpace(rest)) != 0 || osName == "" || arch == "" {
		return Trust{}, ErrSignature
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	pk, ok := key.(ed25519.PublicKey)
	if err != nil || !ok {
		return Trust{}, ErrSignature
	}
	return Trust{id, osName + "-" + arch, pk}, nil
}

const maxRevision = 1<<53 - 1

// Serial is the monotone vX.Y.Z counter used by the Auto release tool.
func Serial(tag string) (uint64, error) {
	p := strings.Split(strings.TrimPrefix(tag, "v"), ".")
	if !strings.HasPrefix(tag, "v") || len(p) != 3 {
		return 0, ErrManifest
	}
	var n uint64
	for i, s := range p {
		v, err := strconv.ParseUint(s, 10, 20)
		if err != nil || strconv.FormatUint(v, 10) != s || v >= 1000000 || (i == 0 && v > 9999) {
			return 0, ErrManifest
		}
		n = n*1000000 + v
	}
	if n >= maxRevision {
		return 0, ErrManifest
	}
	return n + 1, nil
}

type Component struct {
	ID       string            `json:"id"`
	Role     string            `json:"role"`
	Scope    string            `json:"scope"`
	Version  string            `json:"version"`
	Files    []string          `json:"files"`
	Requires map[string]string `json:"requires"`
}

type Block struct {
	Size   int
	SHA256 string
}
type ComponentFile struct {
	Name, SHA256 string
	Size         int64
	Blocks       []Block
	Executable   bool
}
type ChangeSet struct {
	Changed, Removed []string
	Machine          bool
}

// ComponentSet exposes copies only. It can only be constructed by verification.
type ComponentSet struct {
	trust                          Trust
	raw                            []byte
	digest, launch, entry, catalog string
	revision                       uint64
	components                     []Component
	files                          map[string]ComponentFile
	packet                         []byte
}

func (s *ComponentSet) Version() uint64 { return s.revision }
func (s *ComponentSet) Digest() string  { return s.digest }
func (s *ComponentSet) Entry() string   { return s.entry }
func (s *ComponentSet) Launch() string  { return s.launch }
func (s *ComponentSet) Catalog() string { return s.catalog }
func (s *ComponentSet) Components() []Component {
	out := make([]Component, 0, len(s.components))
	for _, c := range s.components {
		c.Files = append([]string(nil), c.Files...)
		req := make(map[string]string, len(c.Requires))
		for k, v := range c.Requires {
			req[k] = v
		}
		c.Requires = req
		out = append(out, c)
	}
	return out
}
func (s *ComponentSet) File(name string) (ComponentFile, bool) {
	f, ok := s.files[name]
	f.Blocks = append([]Block(nil), f.Blocks...)
	return f, ok
}

func sum(data []byte) string { d := sha256.Sum256(data); return hex.EncodeToString(d[:]) }
func (t Trust) envelope(raw []byte) ([]byte, uint64, error) {
	if len(t.key) != 32 || len(raw) < 65 || len(raw) > 16<<20 || !ed25519.Verify(t.key, raw[64:], raw[:64]) {
		return nil, 0, ErrSignature
	}
	parts := bytes.SplitN(raw[64:], []byte{'\n'}, 4)
	if len(parts) != 4 || string(parts[0]) != "quietshift/1" || string(parts[1]) != t.id {
		return nil, 0, ErrSignature
	}
	n, err := strconv.ParseUint(string(parts[2]), 10, 53)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != string(parts[2]) || !utf8.Valid(parts[3]) {
		return nil, 0, ErrManifest
	}
	return parts[3], n, nil
}

// Preserve case of JSON field names. encoding/json by itself accepts aliases
// like "ID", missing members and repeated properties.
type object = map[string]json.RawMessage

func fields(data []byte, keys string) (object, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	if tok, e := d.Token(); e != nil || tok != json.Delim('{') {
		return nil, ErrManifest
	}
	values := object{}
	for d.More() {
		tok, e := d.Token()
		name, ok := tok.(string)
		var value json.RawMessage
		if e != nil || !ok || values[name] != nil || d.Decode(&value) != nil {
			return nil, ErrManifest
		}
		values[name] = value
	}
	if end, e := d.Token(); e != nil || end != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return nil, ErrManifest
	}
	if keys != "" {
		for _, k := range strings.Fields(keys) {
			if values[k] == nil || k != "authorization" && string(values[k]) == "null" {
				return nil, ErrManifest
			}
		}
		if len(values) != len(strings.Fields(keys)) {
			return nil, ErrManifest
		}
	}
	return values, nil
}

func readText(raw []byte) string {
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	return v
}
func validName(name string, machine bool) bool {
	if name == "" || len(utf16.Encode([]rune(name))) > 180 || localFile.MatchString(name) || (machine && !protectedName.MatchString(name)) {
		return false
	}
	for _, p := range strings.Split(name, "/") {
		if !resourcePart.MatchString(p) || reservedPart.MatchString(p) || strings.HasSuffix(p, ".") || strings.HasSuffix(p, " ") {
			return false
		}
	}
	return true
}
func roleEntry(role string) bool {
	return role == "app" || role == "launcher" || role == "supervisor" || role == "bootstrap"
}
func executable(role string) bool { return role != "resource" && role != "library" && role != "sdk" }

func parseFile(raw []byte, sizes map[string]int) (ComponentFile, error) {
	var row []json.RawMessage
	var f ComponentFile
	if json.Unmarshal(raw, &row) != nil || len(row) != 2 {
		return f, ErrManifest
	}
	f.Name = readText(row[0])
	obj, err := fields(row[1], "size sha256 blocks")
	var blocks []json.RawMessage
	if err != nil || json.Unmarshal(obj["size"], &f.Size) != nil || f.Size < 0 || f.Size > 2<<30 ||
		json.Unmarshal(obj["blocks"], &blocks) != nil || len(blocks) > 16384 {
		return f, ErrManifest
	}
	f.SHA256 = readText(obj["sha256"])
	if !componentDigest.MatchString(f.SHA256) {
		return f, ErrManifest
	}
	left := f.Size
	for i, item := range blocks {
		var pair []json.RawMessage
		var b Block
		if json.Unmarshal(item, &pair) != nil || len(pair) != 2 || string(pair[0]) == "null" || json.Unmarshal(pair[0], &b.Size) != nil {
			return f, ErrManifest
		}
		b.SHA256 = readText(pair[1])
		if !componentDigest.MatchString(b.SHA256) || b.Size <= 0 || b.Size > 1<<20 || i+1 < len(blocks) && b.Size < 128<<10 ||
			sizes[b.SHA256] != 0 && sizes[b.SHA256] != b.Size {
			return f, ErrManifest
		}
		sizes[b.SHA256] = b.Size
		left -= int64(b.Size)
		f.Blocks = append(f.Blocks, b)
	}
	if left != 0 {
		return f, ErrManifest
	}
	return f, nil
}

func (s *ComponentSet) parseImage(raw []byte) ([]string, error) {
	im, err := fields(raw, "format version origin framework os arch entry entries")
	var rows []json.RawMessage
	if err != nil || readText(im["format"]) != "quietshift/native/1" || readText(im["framework"]) != "tauri" ||
		readText(im["os"])+"-"+readText(im["arch"]) != s.trust.target || string(im["version"]) != strconv.FormatUint(s.revision, 10) ||
		!bytes.Equal(im["version"], im["origin"]) || json.Unmarshal(im["entries"], &rows) != nil || len(rows) == 0 || len(rows) > 256 {
		return nil, ErrManifest
	}
	s.entry = readText(im["entry"])
	sizes := map[string]int{}
	s.files = map[string]ComponentFile{}
	var names []string
	var total int64
	for _, row := range rows {
		f, e := parseFile(row, sizes)
		total += f.Size
		if e != nil || total > 2<<30 || !validName(f.Name, false) {
			return nil, ErrManifest
		}
		key := strings.ToUpper(f.Name)
		for _, n := range names {
			k := strings.ToUpper(n)
			if k == key || strings.HasPrefix(k, key+"/") || strings.HasPrefix(key, k+"/") {
				return nil, ErrManifest
			}
		}
		names = append(names, f.Name)
		s.files[f.Name] = f
	}
	if s.files[s.entry].Size == 0 {
		return nil, ErrManifest
	}
	return names, nil
}

type protectedFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Exec   bool   `json:"exec"`
}

func (s *ComponentSet) validate(items []json.RawMessage, names []string, auth []byte) error {
	if len(items) < 1 || len(items) > 64 || !roleEntry(s.launch) {
		return ErrManifest
	}
	ids := map[string]Component{}
	unique := map[string]bool{}
	var catalog []protectedFile
	for _, item := range items {
		fieldsC, e := fields(item, "id role scope version requires files")
		var c Component
		if e != nil || json.Unmarshal(item, &c) != nil || len(c.Files) == 0 || c.Requires == nil || !componentID.MatchString(c.ID) ||
			c.ID == "constructor" || c.ID == "prototype" || ids[c.ID].ID != "" {
			return ErrManifest
		}
		if _, e = fields(fieldsC["requires"], ""); e != nil {
			return ErrManifest
		}
		role := c.Role
		machine := c.Scope == "machine"
		if !machine && c.Scope != "user" {
			return ErrManifest
		}
		switch role {
		case "app", "launcher", "bootstrap", "supervisor", "migration":
			if machine || unique[role] {
				return ErrManifest
			}
			unique[role] = true
		case "admin", "service":
			if !machine {
				return ErrManifest
			}
		case "resource", "library", "sdk", "runtime":
		default:
			return ErrManifest
		}
		n, e := Serial(c.Version)
		if e != nil || ((role == "app" || role == "migration") && n != s.revision) ||
			role == "app" && c.Files[0] != s.entry || role == "migration" && (len(c.Files) != 1 || len(c.Requires) != 0) {
			return ErrManifest
		}
		for i, name := range c.Files {
			if len(names) == 0 || names[0] != name || !validName(name, machine) {
				return ErrManifest
			}
			names = names[1:]
			f := s.files[name]
			f.Executable = i == 0 && executable(role)
			if f.Executable && (f.Size == 0 || runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe")) {
				return ErrManifest
			}
			s.files[name] = f
			if machine {
				catalog = append(catalog, protectedFile{name, f.Size, f.SHA256, f.Executable})
			}
		}
		ids[c.ID] = c
		s.components = append(s.components, c)
	}
	if len(names) > 0 || !unique["app"] || !unique[s.launch] {
		return ErrManifest
	}
	for _, c := range s.components {
		for id, minimum := range c.Requires {
			dep := ids[id]
			v, e := Serial(minimum)
			actual, _ := Serial(dep.Version)
			if e != nil || dep.ID == "" || id == c.ID || dep.Role == "migration" || actual < v ||
				c.Scope == "machine" && dep.Scope != "machine" {
				return ErrDependency
			}
		}
	}
	if len(catalog) == 0 {
		if string(auth) != "null" {
			return ErrAuthorization
		}
		return nil
	}
	body, e := json.Marshal(catalog)
	msg := []byte(fmt.Sprintf("quietshift/protected/1\n%s\n%s\n%d\n%s", s.trust.id, s.trust.target, s.revision, body))
	encoded := readText(auth)
	signature, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if e != nil || err != nil || len(encoded) != 88 || len(msg) > 131072 || !ed25519.Verify(s.trust.key, msg, signature) {
		return ErrAuthorization
	}
	s.catalog = sum(body)
	s.packet = append(signature, msg...)
	return nil
}

// VerifyComponents accepts components.qsu signed for this application and OS.
func (t Trust) VerifyComponents(raw []byte) (*ComponentSet, error) {
	body, n, e := t.envelope(raw)
	if e != nil {
		return nil, e
	}
	doc, e := fields(body, "")
	if e != nil {
		return nil, e
	}
	launch := "app"
	if v, ok := doc["launch"]; ok {
		launch = readText(v)
		delete(doc, "launch")
	}
	var items []json.RawMessage
	if len(doc) != 4 || readText(doc["format"]) != "quietshift/components/1" || json.Unmarshal(doc["components"], &items) != nil {
		return nil, ErrManifest
	}
	s := &ComponentSet{trust: t, revision: n, launch: launch, digest: sum(raw), raw: bytes.Clone(raw)}
	names, e := s.parseImage(doc["image"])
	if e != nil {
		return nil, e
	}
	if e = s.validate(items, names, doc["authorization"]); e != nil {
		return nil, e
	}
	return s, nil
}

// VerifyPair binds latest.qsu to the signed group including every block.
func (t Trust) VerifyPair(group, latest []byte) (*ComponentSet, error) {
	s, e := t.VerifyComponents(group)
	if e != nil {
		return nil, e
	}
	body, n, e := t.envelope(latest)
	if e != nil {
		return nil, e
	}
	single := ComponentSet{trust: t, revision: n}
	names, e := single.parseImage(body)
	if e != nil || n != s.revision || single.entry != s.entry || len(names) != 1 || s.launch != "app" {
		return nil, ErrRevision
	}
	f := single.files[s.entry]
	f.Executable = true
	if !reflect.DeepEqual(f, s.files[s.entry]) {
		return nil, ErrIntegrity
	}
	return s, nil
}

// CompareComponents rejects rewrites and changes of role or protection for a
// stable component ID. Hosts must additionally require their mandatory IDs.
func CompareComponents(old, next *ComponentSet) (ChangeSet, error) {
	if old == nil || next == nil || old.revision == 0 || old.trust.id != next.trust.id || old.trust.target != next.trust.target ||
		!old.trust.key.Equal(next.trust.key) || next.revision < old.revision || next.revision == old.revision && old.digest != next.digest {
		return ChangeSet{}, ErrRevision
	}
	result := ChangeSet{Machine: next.catalog != "" && old.catalog != next.catalog}
	find := func(set *ComponentSet, id string) *Component {
		for i := range set.components {
			if set.components[i].ID == id {
				return &set.components[i]
			}
		}
		return nil
	}
	for _, c := range next.components {
		if p := find(old, c.ID); p != nil {
			a, _ := Serial(p.Version)
			b, _ := Serial(c.Version)
			if p.Role != c.Role || p.Scope != c.Scope || b < a {
				return ChangeSet{}, ErrRevision
			}
			if a == b {
				if !reflect.DeepEqual(*p, c) {
					return ChangeSet{}, ErrRevision
				}
				for _, n := range c.Files {
					if next.files[n].SHA256 != old.files[n].SHA256 {
						return ChangeSet{}, ErrRevision
					}
				}
				continue
			}
		}
		result.Changed = append(result.Changed, c.ID)
	}
	for _, p := range old.components {
		if find(next, p.ID) == nil {
			result.Removed = append(result.Removed, p.ID)
		}
	}
	return result, nil
}

// VerifyFile checks the ordered block hashes, whole file digest and exact EOF.
func (s *ComponentSet) VerifyFile(name string, src io.Reader) error {
	f, ok := s.files[name]
	if !ok || src == nil {
		return ErrIntegrity
	}
	h := sha256.New()
	for _, b := range f.Blocks {
		part := sha256.New()
		if _, err := io.CopyN(io.MultiWriter(h, part), src, int64(b.Size)); err != nil || hex.EncodeToString(part.Sum(nil)) != b.SHA256 {
			return ErrIntegrity
		}
	}
	var end [1]byte
	if n, e := src.Read(end[:]); n != 0 || e != io.EOF || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return ErrIntegrity
	}
	return nil
}

// Requirement is an install-time invariant, independent of dependencies
// declared by a release. It can also keep embedded machine roles on the EXE.
type Requirement struct {
	Role, Scope, Minimum string
	SameImage            bool
}

func (s *ComponentSet) Require(pins map[string]Requirement) error {
	if s == nil || s.revision == 0 {
		return ErrManifest
	}
	for id, r := range pins {
		min, e := Serial(r.Minimum)
		if e != nil {
			return e
		}
		found := false
		for _, c := range s.components {
			if c.ID != id {
				continue
			}
			version, _ := Serial(c.Version)
			if c.Role != r.Role || c.Scope != r.Scope || version < min {
				return ErrDependency
			}
			if r.SameImage {
				f := s.files[c.Files[0]]
				f.Name = s.entry
				if version != s.revision || len(c.Files) != 1 || !reflect.DeepEqual(f, s.files[s.entry]) {
					return ErrDependency
				}
			}
			found = true
		}
		if !found {
			return ErrDependency
		}
	}
	return nil
}
