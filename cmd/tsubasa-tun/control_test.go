// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"github.com/AFK-in-RL/tsubasa/relay"
	"net/http/httptest"
	"os"
	"testing"
)

func TestControlAccess(t *testing.T) {
	h := control{users: relay.NewUsers(), token: "test"}.handler()
	for _, tc := range []struct {
		method, token, origin string
		want                  int
	}{
		{"GET", "", "", 401}, {"GET", "Bearer wrong", "", 401}, {"GET", "Bearer test", "", 200}, {"POST", "Bearer test", "https://example.org", 403},
	} {
		r := httptest.NewRequest(tc.method, "http://localhost/v1/users", nil)
		r.Header.Set("Authorization", tc.token)
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("got %d want %d", w.Code, tc.want)
		}
	}
}
func TestUnixControlMode(t *testing.T) {
	path := t.TempDir() + "/c"
	ln, err := controlListen("unix:" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("control socket must be private")
	}
}
