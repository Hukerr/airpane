//go:build windows

package qsbridge

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestQuietShiftSDKVersion(t *testing.T) {
	for _, v := range []string{bundled, "1.0.0", "1.9999.9999"} {
		if !versionOK(v) {
			t.Errorf("rejected %q", v)
		}
	}
	for _, v := range []string{"", "1.0.0-rc.5", "1.0.0-rc.6", "1.1.0-rc.1", "1.010.0", "1.10000.0", "2.0.0", "1.0.0+dev"} {
		if versionOK(v) {
			t.Errorf("accepted %q", v)
		}
	}
}

func TestQuietShiftSDKPlan(t *testing.T) {
	for _, tc := range []struct {
		fields string
		want   time.Duration
	}{
		{`"enabled":false,"intervalMs":0`, 0},
		{`"enabled":true,"intervalMs":1000`, time.Second},
		{`"enabled":true,"intervalMs":3600000`, time.Hour},
		{`"enabled":true,"intervalMs":604800000`, 7 * 24 * time.Hour},
		{`"enabled":true,"intervalMs":604800001`, -1},
		{`"enabled":true,"intervalMs":999`, -1},
		{`"enabled":true,"intervalMs":0`, -1},
		{`"enabled":false,"intervalMs":1000`, -1},
		{`"enabled":false,"intervalMs":-1`, -1},
		{`"enabled":false`, -1},
		{`"intervalMs":0`, -1},
		{`"enabled":null,"intervalMs":0`, -1},
		{`"enabled":true,"intervalMs":1000.5`, -1},
		{`"enabled":"true","intervalMs":3600000`, -1},
	} {
		var p sdkPlan
		err := json.Unmarshal([]byte(`{"format":"quietshift/sdk-plan/1",`+tc.fields+"}"), &p)
		var got time.Duration
		if err == nil {
			got, err = p.interval()
		}
		if tc.want < 0 && err == nil || tc.want >= 0 && (err != nil || got != tc.want) {
			t.Fatalf("%s: got %v, %v", tc.fields, got, err)
		}
		p.Format = "quietshift/sdk-plan/2"
		if _, err := p.interval(); !errors.Is(err, ErrConflict) {
			t.Fatal("unsupported plan accepted")
		}
	}
}

func TestQuietShiftSDKClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		link := make(chan bool, 10)
		link <- false
		done := make(chan error, 1)
		var n int
		go func() {
			done <- watchSDK(ctx, time.Hour, link, func(context.Context) error {
				n++
				time.Sleep(20 * time.Second)
				return nil
			})
		}()
		check := func(want int) {
			t.Helper()
			synctest.Wait()
			if n != want {
				t.Fatalf("got %d SDK requests, want %d", n, want)
			}
		}
		check(0)
		time.Sleep(2 * time.Hour)
		check(0)
		link <- true
		link <- true
		check(1)
		time.Sleep(time.Hour + 19*time.Second)
		check(1)
		time.Sleep(time.Second)
		check(2)
		time.Sleep(time.Minute)
		link <- false
		check(2)
		time.Sleep(3 * time.Hour)
		check(2)
		link <- true
		link <- true
		check(3)
		time.Sleep(time.Minute)
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Hour)
		check(3)
	})
	for _, fail := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			// A successful request covers link changes during the call.
			// If it failed, retry once after the link has settled.
			link := make(chan bool, 10)
			var calls int
			go func() {
				err := watchSDK(t.Context(), time.Hour, link, func(context.Context) error {
					calls++
					if calls == 1 {
						for _, up := range []bool{false, true, false, true, true} {
							link <- up
						}
						if fail {
							return errors.New("offline")
						}
					}
					return nil
				})
				if err != nil {
					t.Error(err)
				}
			}()
			synctest.Wait()
			want := 1
			if fail {
				want++
			}
			if calls != want {
				t.Errorf("failed=%v: got %d requests, want %d", fail, calls, want)
			}
			close(link)
			synctest.Wait()
		})
	}
}
