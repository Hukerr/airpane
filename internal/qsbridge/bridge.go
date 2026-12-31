//go:build windows

package qsbridge

// AirPane owns child tokens, process serialization and timeouts.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"airpane/internal/qsnative"
	"airpane/internal/winapi"
)

type Offer struct {
	Format, ID, Status, Tag, Digest, SDK, Entry, SHA256 string
	Version, Size, Resources                            int64
}
type SDKStatus struct {
	Enabled                 bool
	Policy, Active, Bundled string
}

var activeVersion = regexp.MustCompile(`^1\.(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})$`)

func versionOK(v string) bool {
	actual, err := qsnative.Serial("v" + v)
	minimum, bad := qsnative.Serial("v" + bundled)
	return err == nil && bad == nil && activeVersion.MatchString(v) && actual >= minimum
}

var serial = make(chan struct{}, 1)

type output struct{ buf bytes.Buffer }

func (o *output) Write(p []byte) (int, error) {
	if o.buf.Len()+len(p) > 8192 {
		return 0, ErrConflict
	}
	return o.buf.Write(p)
}

func invoke(ctx context.Context, args []string, manifest []byte, out any) error {
	return invokeScript(ctx, "start.cjs", args, manifest, out)
}

func invokeScript(ctx context.Context, script string, args []string, manifest []byte, out any) error {
	select {
	case serial <- struct{}{}:
		defer func() { <-serial }()
	case <-ctx.Done():
		return ctx.Err()
	}
	dir, err := installed()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "runtime", "node.exe"), append([]string{filepath.Join(dir, script)}, args...)...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	cmd.Env = []string{}
	for _, key := range []string{"SystemRoot", "SystemDrive", "USERPROFILE", "LOCALAPPDATA", "TEMP", "TMP", "HOME", "LANG"} {
		if s, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+s)
		}
	}
	var reply output
	cmd.Stdout = &reply
	cmd.Stdin = bytes.NewReader(manifest)
	cmd.WaitDelay = time.Second
	if err := winapi.StartOrdinary(cmd); err != nil {
		return ErrUnavailable
	}
	if err := cmd.Wait(); err != nil {
		// A running verifier deliberately rejecting the supplied manifest
		// is not the same as a missing or unreachable runtime.
		if reply.buf.Len() != 0 || (len(manifest) > 0 && ctx.Err() == nil && cmd.ProcessState.ExitCode() == 1) {
			return ErrConflict
		}
		return ErrUnavailable
	}
	if json.Unmarshal(reply.buf.Bytes(), out) != nil {
		return ErrConflict
	}
	return nil
}

func RefreshSDK(ctx context.Context) (SDKStatus, error) {
	var s SDKStatus
	if err := invoke(ctx, []string{"sdk", "check"}, nil, &s); err != nil {
		return SDKStatus{}, err
	}
	if !s.Enabled || s.Policy != "compatible" || s.Bundled != bundled || !versionOK(s.Active) {
		return SDKStatus{}, ErrConflict
	}
	return s, nil
}

func InspectCached(ctx context.Context, appID, current string, manifest []byte) (Offer, error) {
	var o Offer
	if len(manifest) == 0 || len(manifest) > 16<<20 {
		return o, ErrConflict
	}
	if err := invoke(ctx, []string{"native", current, "--stdin", "--cached-sdk"}, manifest, &o); err != nil {
		return Offer{}, err
	}
	digest := sha256.Sum256(manifest)
	if o.Format != "quietshift/offer/1" || o.ID != appID || o.Digest != hex.EncodeToString(digest[:]) ||
		!versionOK(o.SDK) || o.Version <= 0 || o.Status != "available" && o.Status != "unchanged" {
		return Offer{}, ErrConflict
	}
	return o, nil
}
