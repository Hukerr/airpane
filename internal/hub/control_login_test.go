//go:build windows

package hub

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"airpane/internal/winapi"
)

func TestControlLoginUpdateHandoff(t *testing.T) {
	for _, tt := range []struct {
		tray, switching bool
		pid             int
		want            DashboardLaunch
	}{
		{true, false, 0, LaunchTray},
		{false, false, 0, LaunchHome},
		{false, false, 321, LaunchUpdate},
		{true, false, 321, LaunchUpdate}, // v1.4.0 replays its original --tray
		{false, true, 321, LaunchControlSwitch},
	} {
		got := DashboardStart(tt.tray, tt.switching, tt.pid)
		if got != tt.want {
			t.Fatalf("startup %+v got %q", tt, got)
		}
	}
	for _, kind := range []DashboardLaunch{LaunchRetryControl, LaunchUpdate, LaunchControlSwitch} {
		d := &daemonController{startup: kind}
		if d.takeDashboardLaunch() != kind || d.takeDashboardLaunch() != LaunchHome {
			t.Fatalf("restart hint missing or repeated: %q", kind)
		}
	}
}

func TestControlLoginIPC(t *testing.T) {
	// Only the request parser, origin token and guard. All valid requests
	// stop at customConfig and cannot launch a helper or request elevation.
	d := &daemonController{hubToken: "test-only", customConfig: true}
	mux := http.NewServeMux()
	d.registerAPI(mux)
	handler := d.wrapIPC(mux)
	const approved = `{"enable":true,"confirm":true}`
	selected := strings.Repeat("e", 64)
	for _, v := range []struct {
		method, token, body string
		status              int
	}{
		{"GET", "test-only", approved, 405},
		{"POST", "", approved, 403},
		{"POST", "test-only", `{"enable":true}`, 400},
		{"POST", "test-only", `{"enable":false,"confirm":false}`, 400},
		{"POST", "test-only", `{"confirm":true}`, 400},
		{"POST", "test-only", `{"enable":true,"confirm":true,"network_token":""}`, 400},
		{"POST", "test-only", `{"enable":false,"confirm":true,"network_token":"` + selected + `"}`, 400},
		{"POST", "test-only", `{"enable":true,"confirm":true,"network_token":"` + selected[:60] + ` --x"}`, 400},
		{"POST", "test-only", `{"enable":true,"confirm":true,"network_token":"` + selected + `"}`, 200},
		{"POST", "test-only", approved, 200},
		{"POST", "test-only", `{"enable":false,"confirm":true}`, 200},
	} {
		req := httptest.NewRequest(v.method, "/api/hub/host/elevated-task", strings.NewReader(v.body))
		req.Header.Set("X-AirPane-Hub-Token", v.token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != v.status || (rec.Code == 200 && (!strings.Contains(rec.Body.String(), "默认方式") || !strings.Contains(rec.Body.String(), `"ok":false`))) {
			t.Fatalf("%+v got %d %s", v, rec.Code, rec.Body.String())
		}
	}
}

func TestControlLoginNetworkApproval(t *testing.T) {
	token := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)
	cancelled := errors.New("cancelled")
	for _, tc := range []struct {
		enable         bool
		token, live    string
		lookups, calls int
		want           error
	}{
		{true, token, token, 1, 1, cancelled},
		{true, token, other, 1, 0, winapi.ErrNetworkChanged},
		{false, token, token, 0, 0, winapi.ErrNetworkChanged},
		{true, token[:60] + " --x", token, 0, 0, winapi.ErrNetworkChanged},
		{true, "", "", 0, 1, cancelled},
		{false, "", "", 0, 1, cancelled},
	} {
		lookups, calls := 0, 0
		err := requestControlSetup(tc.enable, tc.token, func(id string) (winapi.LANProfile, error) {
			lookups++
			if id != tc.token {
				t.Fatal("wrong adapter")
			}
			return winapi.LANProfile{Token: tc.live}, nil
		}, func(on bool, id string) error {
			calls++
			if on != tc.enable || id != tc.token {
				t.Fatal("approval changed")
			}
			return cancelled
		})
		if lookups != tc.lookups || calls != tc.calls || !errors.Is(err, tc.want) {
			t.Fatalf("case %+v: lookups=%d requests=%d error=%v", tc, lookups, calls, err)
		}
	}
}

func TestControlLoginRevokeAfterRestartFailure(t *testing.T) {
	err := switchLogin(false, nil, func() error { return nil }, nil, func() error { return winapi.ErrOrdinaryAccess })
	if !errors.Is(err, winapi.ErrControlRestart) || winapi.ControlFailureExit(err) != winapi.ControlFailureExit(winapi.ErrControlRestart) {
		t.Fatal("dashboard must report revocation even when ordinary restart fails")
	}
}

func TestControlLoginGrantChanged(t *testing.T) {
	ports := winapi.LANPorts{TCP: 9477, Discovery: 9478, Media: 9479}
	for _, tc := range []struct {
		token         string
		tcp           int
		readErr, want error
	}{
		{"a", 9477, nil, nil},
		{"b", 9477, nil, winapi.ErrControlChanged},
		{"a", 9800, nil, winapi.ErrControlChanged},
		{"", 0, winapi.ErrOrdinaryAccess, winapi.ErrOrdinaryAccess},
		{"", 0, winapi.ErrControlDisabled, winapi.ErrControlDisabled},
	} {
		removed, activated := false, false
		err := switchLogin(true, func() error { return nil }, func() error { removed = true; return nil }, func() error {
			err := verifyControlGrant("a", ports, func() (string, winapi.LANPorts, error) {
				p := ports
				p.TCP = tc.tcp
				return tc.token, p, tc.readErr
			})
			if err != nil {
				return err
			}
			activated = true
			return nil
		}, nil)
		if !errors.Is(err, tc.want) || activated != (tc.want == nil) || removed == activated {
			t.Fatalf("case %+v: activation=%v rollback=%v failure=%v", tc, activated, removed, err)
		}
	}
	fail := func() error { return winapi.ErrOrdinaryAccess }
	err := switchLogin(true, func() error { return nil }, fail, fail, nil)
	if !errors.Is(err, winapi.ErrControlRollback) || winapi.ControlFailureExit(err) != winapi.ControlFailureExit(winapi.ErrControlRollback) {
		t.Fatal("rollback failure masked by original cause")
	}
}

func TestControlLoginSwitch(t *testing.T) {
	for _, test := range []struct {
		enable     bool
		fail, want string
	}{
		{true, "", "register,activate"},
		{true, "register", "register"},
		{true, "activate", "register,activate,remove"},
		{false, "", "remove,ordinary"},
		{false, "remove", "remove"},
		{false, "ordinary", "remove,ordinary"},
	} {
		var trace []string
		step := func(name string) func() error {
			return func() error {
				trace = append(trace, name)
				if test.fail == name {
					return errors.New("simulated failure")
				}
				return nil
			}
		}
		err := switchLogin(test.enable, step("register"), step("remove"), step("activate"), step("ordinary"))
		if (err != nil) != (test.fail != "") || strings.Join(trace, ",") != test.want {
			t.Fatalf("%+v got %v %v", test, trace, err)
		}
	}
}
