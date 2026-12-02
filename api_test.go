package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testAPI(f *fakeRing) *ringAPI {
	return newRingAPI(f.srv.URL, f.srv.URL, newHardwareID(), nil)
}

func TestPasswordGrantWithTwoFactor(t *testing.T) {
	f := newFakeRing(t)
	a := testAPI(f)
	ctx := context.Background()

	_, err := a.passwordGrant(ctx, testEmail, testPassword, "")
	var te *twoFactorError
	if !errors.As(err, &te) || te.State != "sms" || te.Phone != "+49xxxxxx89" {
		t.Fatalf("expected the 2FA step, got %v", err)
	}
	if _, err := a.passwordGrant(ctx, testEmail, testPassword, "000000"); !errors.Is(err, errCodeInvalid) {
		t.Errorf("wrong code: %v", err)
	}
	ts, err := a.passwordGrant(ctx, testEmail, testPassword, testCode)
	if err != nil || ts.Access == "" || ts.Refresh == "" {
		t.Fatalf("right code: %v %+v", err, ts)
	}
}

func TestPasswordGrantErrors(t *testing.T) {
	f := newFakeRing(t)
	f.needs2FA = false
	a := testAPI(f)
	ctx := context.Background()
	if _, err := a.passwordGrant(ctx, testEmail, "wrong", ""); !errors.Is(err, errLogin) {
		t.Errorf("wrong password: %v", err)
	}
	if _, err := a.passwordGrant(ctx, testEmail, testPassword, ""); err != nil {
		t.Errorf("no 2FA account: %v", err)
	}
	for status, want := range map[int]error{429: errRateLimited} {
		f.oauthState = status
		if _, err := a.passwordGrant(ctx, testEmail, testPassword, ""); !errors.Is(err, want) {
			t.Errorf("status %d: %v", status, err)
		}
	}
	f.oauthState = 503
	_, err := a.passwordGrant(ctx, testEmail, testPassword, "")
	var se *statusError
	if !errors.As(err, &se) || se.Status != 503 {
		t.Errorf("503: %v", err)
	}
	for _, e := range []error{errLogin, errCodeInvalid, err} {
		if strings.Contains(e.Error(), testPassword) {
			t.Errorf("the password is in an error: %v", e)
		}
	}
}

func TestSessionRefreshesAndRotatesTheToken(t *testing.T) {
	f := newFakeRing(t)
	f.needs2FA = false
	a := testAPI(f)
	ctx := context.Background()
	ts, err := a.passwordGrant(ctx, testEmail, testPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	var saved []string
	s := newSession(a, ts, func(r string) { saved = append(saved, r) })

	// Expired access token: the 401 triggers one refresh, the call succeeds, the new refresh token is handed out.
	f.expireAccess()
	var body map[string]any
	if err := s.call(ctx, "GET", "/ring_devices", nil, &body); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 1 || saved[0] != f.refresh || saved[0] == ts.Refresh {
		t.Errorf("rotated refresh token not reported: %v", saved)
	}
	if f.refreshes != 1 {
		t.Errorf("refreshes: %d", f.refreshes)
	}

	// An access token about to expire is refreshed before the request.
	s.mu.Lock()
	s.expires = time.Now().Add(10 * time.Second)
	s.mu.Unlock()
	if err := s.call(ctx, "GET", "/ring_devices", nil, &body); err != nil {
		t.Fatal(err)
	}
	if f.refreshes != 2 || len(saved) != 2 {
		t.Errorf("refreshes %d, saved %d", f.refreshes, len(saved))
	}

	// Revoked: the refresh fails with errRevoked.
	f.revoke()
	if err := s.call(ctx, "GET", "/ring_devices", nil, &body); !errors.Is(err, errRevoked) {
		t.Errorf("revoked: %v", err)
	}
}

func TestResumeSessionRefreshesFirst(t *testing.T) {
	f := newFakeRing(t)
	f.needs2FA = false
	a := testAPI(f)
	ts, _ := a.passwordGrant(context.Background(), testEmail, testPassword, "")
	s := resumeSession(a, ts.Refresh, nil)
	var body map[string]any
	if err := s.call(context.Background(), "GET", "/ring_devices", nil, &body); err != nil {
		t.Fatal(err)
	}
	if f.refreshes != 1 {
		t.Errorf("refreshes: %d", f.refreshes)
	}
}

func TestHardwareIDIsSent(t *testing.T) {
	f := newFakeRing(t)
	f.needs2FA = false
	a := testAPI(f)
	_, _ = a.passwordGrant(context.Background(), testEmail, testPassword, "")
	if !f.hardware[a.hardware] || len(f.hardware) != 1 {
		t.Errorf("hardware IDs seen: %v", f.hardware)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var other atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("the bearer token reached another host")
		}
	}))
	defer evil.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL, http.StatusFound)
	}))
	defer api.Close()
	a := newRingAPI(api.URL, api.URL, newHardwareID(), nil)
	s := newSession(a, tokenSet{Access: "tok", Refresh: "ref", Expires: 3600}, nil)
	err := s.call(context.Background(), "GET", "/ring_devices", nil, nil)
	var se *statusError
	if !errors.As(err, &se) || se.Status != http.StatusFound {
		t.Errorf("expected the 302 as an error, got %v", err)
	}
	if other.Load() != 0 {
		t.Error("the redirect was followed")
	}
}

func TestResponseSizeIsLimited(t *testing.T) {
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", maxJSONBody+10)))
	}))
	defer big.Close()
	a := newRingAPI(big.URL, big.URL, newHardwareID(), nil)
	s := newSession(a, tokenSet{Access: "tok", Refresh: "ref", Expires: 3600}, nil)
	if err := s.call(context.Background(), "GET", "/ring_devices", nil, nil); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("oversized answer accepted: %v", err)
	}
}

func TestRequestsHaveADeadline(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()
	a := newRingAPI(slow.URL, slow.URL, newHardwareID(), &http.Client{Timeout: 150 * time.Millisecond})
	s := newSession(a, tokenSet{Access: "tok", Refresh: "ref", Expires: 3600}, nil)
	start := time.Now()
	if err := s.call(context.Background(), "GET", "/ring_devices", nil, nil); err == nil {
		t.Error("expected a timeout")
	}
	if time.Since(start) > 5*time.Second {
		t.Error("the request did not time out")
	}
}
