//go:build windows

package hub

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestControlLoginIPC(t *testing.T) {
	// Only the request parser, origin token and guard. All valid requests
	// stop at customConfig and cannot launch a helper or request elevation.
	d := &daemonController{hubToken: "test-only", customConfig: true}
	mux := http.NewServeMux()
	d.registerAPI(mux)
	handler := d.wrapIPC(mux)
	const approved = `{"enable":true,"confirm":true}`
	for _, v := range []struct {
		method, token, body string
		status              int
	}{
		{"GET", "test-only", approved, 405},
		{"POST", "", approved, 403},
		{"POST", "test-only", `{"enable":true}`, 400},
		{"POST", "test-only", `{"enable":false,"confirm":false}`, 400},
		{"POST", "test-only", `{"confirm":true}`, 400},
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
