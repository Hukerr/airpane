//go:build windows

package updater

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"airpane/internal/qsbridge"
)

func TestQuietShiftTrustAndAgreement(t *testing.T) {
	real, err := trustedChannel()
	if err != nil || real.base != "https://raw.githubusercontent.com/Hukerr/airpane/quietshift-updates/" {
		t.Fatal(real.base, err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := channel{key: pub}
	n := releaseNumber("v1.5.1")
	if n != 1000005000002 || versionName(n) != "1.5.1" || releaseNumber("1.5.1-beta") != 0 {
		t.Fatal(n)
	}
	hash := strings.Repeat("b", 64)
	signed := func(id, entry, arch string, blocks any) []byte {
		file := map[string]any{"size": maxBlock, "sha256": hash, "blocks": blocks}
		doc := map[string]any{"format": "quietshift/native/1", "version": n, "origin": n, "framework": "tauri", "os": "win32", "arch": arch, "entry": entry, "entries": [][]any{{entry, file}}}
		r, _ := json.Marshal(doc)
		b := append([]byte(fmt.Sprintf("quietshift/1\n%s\n%d\n", id, n)), r...)
		return append(ed25519.Sign(priv, b), b...)
	}
	blocks := [][]any{{maxBlock, hash}}
	b := signed(application, TargetAsset, "x64", blocks)
	testNotModified(t, c, b)
	img, err := c.decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := real.decode(b); !errors.Is(err, errSignature) {
		t.Fatal("test key accepted in production")
	}
	o := qsbridge.Offer{Format: "quietshift/offer/1", ID: application, Status: "available", Version: n, Tag: "v1.5.1", SHA256: hash, Entry: TargetAsset, Size: maxBlock, Resources: 1, Digest: sha(b), SDK: "1.0.0"}
	if err = agree(b, img, n-1, o); err != nil {
		t.Fatal(err)
	}
	for i, mutate := range []func(*qsbridge.Offer){
		func(x *qsbridge.Offer) { x.Version++ }, func(x *qsbridge.Offer) { x.Tag = "v1.5.2" }, func(x *qsbridge.Offer) { x.Entry = "other.exe" },
		func(x *qsbridge.Offer) { x.Size++ }, func(x *qsbridge.Offer) { x.Resources++ }, func(x *qsbridge.Offer) { x.SHA256 = sha(nil) },
		func(x *qsbridge.Offer) { x.Digest = "" }, func(x *qsbridge.Offer) { x.Status = "unchanged" }, func(x *qsbridge.Offer) { x.ID = "other" },
	} {
		wrong := o
		mutate(&wrong)
		if !errors.Is(agree(b, img, n-1, wrong), qsbridge.ErrConflict) {
			t.Fatal("unchecked disagreement", i)
		}
	}
	for _, bad := range [][]byte{signed("other", TargetAsset, "x64", blocks), signed(application, "../test.exe", "x64", blocks), signed(application, TargetAsset, "arm64", blocks), signed(application, TargetAsset, "x64", [][]any{{11, hash}})} {
		if _, err := c.decode(bad); err == nil {
			t.Fatal("foreign or incomplete manifest accepted")
		}
	}
	u := &Upgrade{dir: t.TempDir(), img: img, raw: b}
	if err := u.remember(c); err != nil {
		t.Fatal(err)
	}
	u.img.serial--
	if !errors.Is(u.remember(c), errRejected) {
		t.Fatal("watermark lowered")
	}
	b[len(b)-1] ^= 1
	if _, err = c.decode(b); !errors.Is(err, errSignature) {
		t.Fatal("modified manifest accepted")
	}
}
func TestQuietShiftSDKTrialDefersActivation(t *testing.T) {
	m := NewManager()
	m.ready = &Upgrade{}
	m.sdkCycle.Lock()
	defer m.sdkCycle.Unlock()
	if _, err := m.Activate(DashboardState{Tray: true}); !errors.Is(err, errBusy) {
		t.Fatal("tried to replace the SDK supervisor during refresh", err)
	}
	if m.Ready() == nil || !m.stageMu.TryLock() {
		t.Fatal("lost staged work while SDK busy")
	}
	m.stageMu.Unlock()
}

func TestQuietShiftDashboardState(t *testing.T) {
	for _, v := range []DashboardState{{Tray: true, Tab: "about"}, {View: "device", Tab: "general", Selected: "\n"}, {View: "settings", Tab: "https://example.org"}, {View: "device", Tab: "general", Scroll: -1}} {
		if v.Valid() {
			t.Fatal(v)
		}
	}
	if !(DashboardState{Tray: true}).Valid() || !(DashboardState{View: "settings", Tab: "security", Selected: "host:desk"}).Valid() {
		t.Fatal("missing valid state")
	}
}
