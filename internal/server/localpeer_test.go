package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"testing"
)

func TestSameUserSelfCheck(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	// The self-check does a real lookup of a real connection, so it covers the parsing of
	// /proc/net/tcp on whatever byte order this machine has.
	s := newGuardServer(t, "")
	if !s.EnableSameUserOnly() {
		t.Skip("this system does not expose connection owners in /proc/net/tcp")
	}
	if !s.sameUserOnly {
		t.Fatal("EnableSameUserOnly returned true but did not switch the check on")
	}
}

func TestSameUserCheckAllowsOwnConnections(t *testing.T) {
	s := newGuardServer(t, "")
	if !s.EnableSameUserOnly() {
		t.Skip("this system does not expose connection owners in /proc/net/tcp")
	}
	ts := httptest.NewUnstartedServer(s.Handler())
	ts.Config.ConnContext = s.ConnContext
	ts.Start()
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/api/presets")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("own connection: status %d, want 200", resp.StatusCode)
	}
}

func TestSameUserCheckRefusesOtherAccounts(t *testing.T) {
	s := newGuardServer(t, "")
	s.sameUserOnly = true
	h := s.Handler()
	for _, tc := range []struct {
		name    string
		verdict peerVerdict
		want    int
	}{
		{"same account", peerVerdict{checked: true, allowed: true, uid: os.Getuid()}, http.StatusOK},
		{"another account", peerVerdict{checked: true, allowed: false, uid: 65534}, http.StatusForbidden},
		{"owner unknown", peerVerdict{checked: true, allowed: false, uid: -1}, http.StatusForbidden},
		{"not a loopback peer", peerVerdict{}, http.StatusOK},
	} {
		req := httptest.NewRequest("GET", "http://127.0.0.1:7682/api/presets", nil)
		req = req.WithContext(context.WithValue(req.Context(), peerVerdictKey{}, &peerCheck{v: tc.verdict}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
}

func TestLookupPeerIgnoresNonLoopback(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if v := lookupPeer(a); v.checked {
		t.Fatalf("a non-TCP connection must not be judged, got %+v", v)
	}
}
