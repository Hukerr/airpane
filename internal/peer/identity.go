// Package peer authenticates AirPane computers independently of their addresses.
package peer

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"airpane/internal/winapi"
)

var ErrIdentityChanged = errors.New("对方设备身份已改变")

type Grant struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Identity struct {
	ID   string
	cert tls.Certificate
	path string

	mu      sync.Mutex
	grants  []Grant
	invites map[string]time.Time
}

func ValidID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 64 && err == nil
}

func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

func Open(dir string) (*Identity, error) {
	var identity *Identity
	err := winapi.AsOrdinary(func() error {
		var err error
		identity, err = openIdentity(dir)
		return err
	})
	return identity, err
}

func openIdentity(dir string) (*Identity, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(dir, "identity.key")
	key, err := os.ReadFile(keyPath)
	if errors.Is(err, os.ErrNotExist) {
		_, key, err = ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		f, err := os.OpenFile(keyPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(key)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			_ = os.Remove(keyPath)
			return nil, errors.Join(err, closeErr)
		}
	} else if err != nil {
		return nil, err
	}
	if len(key) != ed25519.PrivateKeySize || !ed25519.NewKeyFromSeed(key[:32]).Equal(ed25519.PrivateKey(key)) {
		return nil, errors.New("设备身份文件损坏")
	}
	private := ed25519.PrivateKey(key)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "AirPane"},
		NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, private.Public(), private)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	id := &Identity{
		ID: Fingerprint(leaf), path: filepath.Join(dir, "authorized.json"),
		cert:    tls.Certificate{Certificate: [][]byte{der}, PrivateKey: private, Leaf: leaf},
		invites: make(map[string]time.Time),
	}
	data, err := os.ReadFile(id.path)
	if err == nil {
		err = json.Unmarshal(data, &id.grants)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return id, nil
}

func (i *Identity) ServerTLS() *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{i.cert},
		ClientAuth:   tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13,
	}
}

func (i *Identity) ClientTLS(expected string) *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{i.cert}, MinVersion: tls.VersionTLS13,
		// Devices have self-signed keys. Pin the public key, not a DNS name.
		InsecureSkipVerify: true,
		VerifyConnection: func(c tls.ConnectionState) error {
			if len(c.PeerCertificates) != 1 || Fingerprint(c.PeerCertificates[0]) != expected {
				return ErrIdentityChanged
			}
			return nil
		},
	}
}

func (i *Identity) Grants() []Grant {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.grants)
}

func (i *Identity) Allowed(id string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.ContainsFunc(i.grants, func(g Grant) bool { return g.ID == id })
}

func (i *Identity) Invite() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	clear(i.invites)
	token := rand.Text()
	i.invites[token] = time.Now().Add(10 * time.Minute)
	return token
}

func (i *Identity) Authorize(g Grant, token string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !ValidID(g.ID) || g.ID == i.ID || len(g.Name) > 256 {
		return errors.New("无效的设备身份")
	}
	if token != "" && !time.Now().Before(i.invites[token]) {
		return errors.New("连接码已使用或已过期，请重新复制")
	}
	next := slices.DeleteFunc(slices.Clone(i.grants), func(prev Grant) bool { return prev.ID == g.ID })
	if err := i.save(append(next, g)); err != nil {
		return err
	}
	delete(i.invites, token)
	return nil
}

// RenameGrant updates only an existing TLS identity, never reviving a revoked grant.
func (i *Identity) RenameGrant(id, name string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	for n, grant := range i.grants {
		if grant.ID == id && grant.Name != name && name != "" && len(name) <= 256 {
			next := slices.Clone(i.grants)
			next[n].Name = name
			return i.save(next)
		}
	}
	return nil
}

func (i *Identity) Revoke(id string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.save(slices.DeleteFunc(slices.Clone(i.grants), func(g Grant) bool { return g.ID == id }))
}

func (i *Identity) save(next []Grant) error {
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := winapi.WriteUserData(i.path, data); err != nil {
		return err
	}
	i.grants = next
	return nil
}
