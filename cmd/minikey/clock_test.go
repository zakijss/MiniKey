package main

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// With the device clock years off, a server whose certificate verifies at
// the time it reports corrects it; a stranger's certificate, or a reported
// time before the release, doesn't.
func TestClockAtServerTime(t *testing.T) {
	date := ""
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if date != "" {
			w.Header().Set("Date", date)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	oldURLs, oldRoots := clockURLs, clockRoots
	t.Cleanup(func() { clockURLs, clockRoots = oldURLs, oldRoots })
	clockURLs = []string{srv.URL}

	clockRoots = x509.NewCertPool() // trusts nothing
	if a := (&app{}); a.checkClock(true) || a.checked.Load() {
		t.Fatal("an unknown certificate was trusted")
	}

	clockRoots = x509.NewCertPool()
	clockRoots.AddCert(srv.Certificate())
	a := &app{}
	if !a.checkClock(true) || time.Duration(a.skew.Load()).Abs() > 2*time.Second {
		t.Fatalf("not corrected: skew %v", time.Duration(a.skew.Load()))
	}

	date = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).Format(http.TimeFormat)
	if a := (&app{}); a.checkClock(true) {
		t.Error("a time before the release was taken")
	}
}
