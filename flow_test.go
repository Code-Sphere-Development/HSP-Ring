package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// secretsAbsent fails if any secret shows up in s.
func (e *env) secretsAbsent(t *testing.T, what, s string, secrets ...string) {
	t.Helper()
	for _, sec := range append(secrets, testPassword) {
		if sec != "" && strings.Contains(s, sec) {
			t.Errorf("%s contains a secret", what)
		}
	}
}

func TestAddFlowWithTwoFactor(t *testing.T) {
	e := newEnv(t)
	res, err := e.act(t, "login", map[string]string{"email": " " + testEmail + " ", "password": testPassword})
	if err != nil {
		t.Fatal(err)
	}
	if res["status"] != "2fa_required" || res["method"] != "sms" || res["phone"] != "+49xxxxxx89" || res["session"] == "" {
		t.Fatalf("step 1: %v", res)
	}
	sid := res["session"].(string)

	// A wrong code keeps the session for another try.
	if _, err := e.act(t, "login_code", map[string]string{"session": sid, "code": "000000"}); errCode(err) != "code_invalid" {
		t.Fatalf("wrong code: %v", err)
	}
	// Not digits: rejected before Ring is asked.
	grants := e.f.grants
	if _, err := e.act(t, "login_code", map[string]string{"session": sid, "code": "12ab"}); errCode(err) != "invalid_code" {
		t.Errorf("non-digit code: %v", err)
	}
	if e.f.grants != grants {
		t.Error("Ring was asked about an invalid code")
	}
	res, err = e.act(t, "login_code", map[string]string{"session": sid, "code": " 123 456 "})
	if err != nil {
		t.Fatal(err)
	}
	if res["status"] != "ok" || res["session"] != sid {
		t.Fatalf("step 2: %v", res)
	}
	devs := res["devices"].([]any)
	if len(devs) != 4 {
		t.Fatalf("devices: %v", devs)
	}
	var names []string
	for _, d := range devs {
		names = append(names, d.(map[string]any)["name"].(string))
		if d.(map[string]any)["known"] != false {
			t.Errorf("known before adding: %v", d)
		}
	}
	if strings.Join(names, ",") != "Flur,Garage,Haustür,Zugang" {
		t.Errorf("order: %v", names)
	}
	raw, _ := json.Marshal(res)
	e.secretsAbsent(t, "login result", string(raw), "access-1", "refresh-1")

	// After a successful sign-in the password is gone from memory.
	e.h.mu.Lock()
	ls := e.h.login[sid]
	e.h.mu.Unlock()
	if ls == nil || ls.password != "" {
		t.Errorf("the password is still kept: %+v", ls)
	}
	// And the session cannot be used for a second code step.
	if _, err := e.act(t, "login_code", map[string]string{"session": sid, "code": testCode}); errCode(err) != "session_expired" {
		t.Errorf("reuse of a finished session: %v", err)
	}

	// Add one device by ID.
	add, err := e.act(t, "add", map[string]any{"session": sid, "ids": []int64{111}})
	if err != nil {
		t.Fatal(err)
	}
	if got := add["added"].([]any); len(got) != 1 || got[0] != "Haustür" {
		t.Errorf("added: %v", add)
	}
	raw, _ = json.Marshal(add)
	e.secretsAbsent(t, "add result", string(raw), "access-1", "refresh-1")
	if _, err := e.act(t, "add", map[string]any{"session": sid, "ids": []int64{111}}); errCode(err) != "session_expired" {
		t.Errorf("a used session can be reused: %v", err)
	}

	// The stored file: refresh token, no password, mode 0600.
	file := filepath.Join(e.dir, accountsFile)
	b, _ := os.ReadFile(file)
	e.secretsAbsent(t, "accounts.json", string(b), "access-1")
	if !strings.Contains(string(b), f(e)) {
		t.Errorf("the refresh token is not stored")
	}
	if st, _ := os.Stat(file); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}

	// The account is listed, "known" shows for added devices, the rest can be added without a new sign-in.
	list, _ := e.act(t, "list", nil)
	if len(list["accounts"].([]any)) != 1 || len(list["devices"].([]any)) != 1 {
		t.Fatalf("list: %v", list)
	}
	acct := list["accounts"].([]any)[0].(map[string]any)["id"].(string)
	res, err = e.act(t, "account_devices", map[string]string{"account": acct})
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, d := range res["devices"].([]any) {
		m := d.(map[string]any)
		known[m["name"].(string)] = m["known"].(bool)
	}
	if !known["Haustür"] || known["Garage"] || known["Flur"] {
		t.Errorf("known flags: %v", known)
	}
	add, err = e.act(t, "add", map[string]any{"account": acct, "all": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(add["added"].([]any)) != 3 {
		t.Errorf("added: %v", add)
	}
	if _, err := e.act(t, "add", map[string]any{"account": acct, "all": true}); errCode(err) != "no_devices" {
		t.Errorf("nothing new: %v", err)
	}
	list, _ = e.act(t, "list", nil)
	var order []string
	for _, d := range list["devices"].([]any) {
		order = append(order, d.(map[string]any)["name"].(string))
	}
	if strings.Join(order, ",") != "Flur,Garage,Haustür,Zugang" {
		t.Errorf("list order: %v", order)
	}
}

// f is the refresh token the fake currently considers valid.
func f(e *env) string {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	return e.f.refresh
}

func TestLoginErrors(t *testing.T) {
	e := newEnv(t)
	for name, p := range map[string]map[string]string{
		"no email":    {"email": "", "password": "x"},
		"bad email":   {"email": "not-an-email", "password": "x"},
		"no password": {"email": testEmail, "password": ""},
	} {
		if _, err := e.act(t, "login", p); errCode(err) != "invalid_args" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := e.act(t, "login", map[string]string{"email": testEmail, "password": "wrong"}); errCode(err) != "login_failed" {
		t.Errorf("wrong password: %v", err)
	}
	e.f.oauthState = 429
	if _, err := e.act(t, "login", map[string]string{"email": testEmail, "password": testPassword}); errCode(err) != "rate_limited" {
		t.Errorf("rate limit: %v", err)
	}
	e.f.oauthState = 500
	if _, err := e.act(t, "login", map[string]string{"email": testEmail, "password": testPassword}); errCode(err) != "cloud_error" {
		t.Errorf("cloud error: %v", err)
	}
	if _, err := e.act(t, "login_code", map[string]string{"session": "nope", "code": testCode}); errCode(err) != "session_expired" {
		t.Errorf("unknown session: %v", err)
	}
	if _, err := e.act(t, "add", map[string]any{"session": "nope", "all": true}); errCode(err) != "session_expired" {
		t.Errorf("add with unknown session: %v", err)
	}
	if _, err := e.act(t, "add", map[string]any{"all": true}); errCode(err) != "invalid_args" {
		t.Errorf("add without session or account: %v", err)
	}
	if _, err := e.act(t, "add", map[string]any{"account": "x", "session": "y", "all": true}); errCode(err) != "invalid_args" {
		t.Errorf("add with both: %v", err)
	}
	if _, err := e.act(t, "add", map[string]any{"account": "zzz", "all": true}); errCode(err) != "not_found" {
		t.Errorf("unknown account: %v", err)
	}
	if _, err := e.act(t, "nope", nil); errCode(err) != "unknown_action" {
		t.Errorf("unknown action: %v", err)
	}
	if _, err := e.act(t, "refresh", nil); errCode(err) != "not_configured" {
		t.Errorf("refresh without account: %v", err)
	}
}

func TestTooManyWrongCodesEndTheSession(t *testing.T) {
	e := newEnv(t)
	res, _ := e.act(t, "login", map[string]string{"email": testEmail, "password": testPassword})
	sid := res["session"].(string)
	for i := 0; i < maxCodeTries; i++ {
		if _, err := e.act(t, "login_code", map[string]string{"session": sid, "code": "000000"}); errCode(err) != "code_invalid" {
			t.Fatalf("try %d: %v", i, err)
		}
	}
	if _, err := e.act(t, "login_code", map[string]string{"session": sid, "code": testCode}); errCode(err) != "session_expired" {
		t.Errorf("session survives %d wrong codes: %v", maxCodeTries, err)
	}
}

func TestLoginSessionsAreBounded(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < maxLoginSession+3; i++ {
		if _, err := e.act(t, "login", map[string]string{"email": testEmail, "password": testPassword}); err != nil {
			t.Fatal(err)
		}
	}
	e.h.mu.Lock()
	n := len(e.h.login)
	e.h.mu.Unlock()
	if n > maxLoginSession {
		t.Errorf("%d sessions kept", n)
	}
}

func TestSameAccountKeepsItsHardwareID(t *testing.T) {
	e := newEnv(t)
	e.signInAndAdd(t)
	first := len(e.f.hardware)
	if _, err := e.act(t, "login", map[string]string{"email": strings.ToLower(testEmail), "password": testPassword}); err != nil {
		t.Fatal(err)
	}
	if len(e.f.hardware) != first {
		t.Errorf("a new hardware ID was used for the same account: %v", e.f.hardware)
	}
}

func TestRemoveDeviceAndAccount(t *testing.T) {
	e := newEnv(t)
	add := e.signInAndAdd(t)
	acct := add["account"].(string)
	r := e.runner(t)
	r.round(e.ctx)

	if _, err := e.act(t, "remove", map[string]any{"account": acct, "id": 999}); errCode(err) != "not_found" {
		t.Errorf("unknown device: %v", err)
	}
	if _, err := e.act(t, "remove", map[string]any{"account": acct, "id": 222}); err != nil {
		t.Fatal(err)
	}
	if len(e.out.removed) != 1 || e.out.removed[0] != "ring-222" {
		t.Errorf("removed: %v", e.out.removed)
	}
	list, _ := e.act(t, "list", nil)
	if len(list["devices"].([]any)) != 3 {
		t.Errorf("list: %v", list)
	}
	// After a restart the removed device stays away.
	e.restart(t)
	e.runner(t).round(e.ctx)
	if e.out.upserts("ring-222") != 0 || e.out.upserts("ring-111") != 1 {
		t.Error("the removed device came back or a kept one is missing")
	}

	// Removing the last devices drops the account (and its token).
	_, _ = e.act(t, "remove", map[string]any{"account": acct, "id": 111})
	_, _ = e.act(t, "remove", map[string]any{"account": acct, "id": 555})
	res, err := e.act(t, "remove", map[string]any{"account": acct, "id": 333})
	if err != nil || res["account_removed"] != true {
		t.Fatalf("%v %v", res, err)
	}
	list, _ = e.act(t, "list", nil)
	if len(list["accounts"].([]any)) != 0 {
		t.Errorf("account still listed: %v", list)
	}
	if b, _ := os.ReadFile(filepath.Join(e.dir, accountsFile)); strings.Contains(string(b), "refresh-") {
		t.Errorf("token still stored: %s", b)
	}
	if _, err := e.act(t, "remove_account", map[string]any{"account": acct}); errCode(err) != "not_found" {
		t.Errorf("second removal: %v", err)
	}
}

func TestRemoveAccountRemovesAllDevices(t *testing.T) {
	e := newEnv(t)
	acct := e.signInAndAdd(t)["account"].(string)
	e.runner(t).round(e.ctx)
	if _, err := e.act(t, "remove_account", map[string]any{"account": acct}); err != nil {
		t.Fatal(err)
	}
	if len(e.out.removed) != 4 {
		t.Errorf("removed: %v", e.out.removed)
	}
	e.h.mu.Lock()
	n := len(e.h.runners)
	e.h.mu.Unlock()
	if n != 0 {
		t.Error("runner keeps running")
	}
}

func TestTwoAccounts(t *testing.T) {
	e := newEnv(t)
	e.signInAndAdd(t)
	// A second account with its own sign-in: the fake knows one user only, so
	// store a second entry directly and check that both are served.
	second := accountEntry{ID: accountID("b@b.de"), Email: "b@b.de", Hardware: newHardwareID(), Refresh: "other", Devices: []deviceRef{{ID: 777, Name: "Zweit"}}}
	if err := e.h.store.put(second); err != nil {
		t.Fatal(err)
	}
	e.restart(t)
	list, _ := e.act(t, "list", nil)
	if len(list["accounts"].([]any)) != 2 || len(list["devices"].([]any)) != 5 {
		t.Fatalf("list: %v", list)
	}
}

// Parallel wrong codes cannot exceed the attempt cap: the attempt is
// reserved under the lock before Ring is asked.
func TestParallelWrongCodesRespectTheCap(t *testing.T) {
	e := newEnv(t)
	res, err := e.act(t, "login", map[string]string{"email": testEmail, "password": testPassword})
	if err != nil {
		t.Fatal(err)
	}
	sid := res["session"].(string)
	base := e.f.grants
	var wg sync.WaitGroup
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, _ := json.Marshal(map[string]string{"session": sid, "code": "000000"})
			_, _ = e.h.Action(e.ctx, "login_code", b)
		}()
	}
	wg.Wait()
	e.f.mu.Lock()
	reached := e.f.grants - base
	e.f.mu.Unlock()
	if reached > maxCodeTries {
		t.Errorf("%d code attempts reached Ring, at most %d allowed", reached, maxCodeTries)
	}
	// Even the right code no longer works once the cap is used up.
	if reached == maxCodeTries {
		if _, err := e.act(t, "login_code", map[string]string{"session": sid, "code": testCode}); errCode(err) != "session_expired" {
			t.Errorf("after the cap: %v", err)
		}
	}
}

func TestBusySessionIsRejected(t *testing.T) {
	e := newEnv(t)
	res, _ := e.act(t, "login", map[string]string{"email": testEmail, "password": testPassword})
	sid := res["session"].(string)
	e.h.mu.Lock()
	e.h.login[sid].busy = true
	e.h.mu.Unlock()
	if _, err := e.act(t, "login_code", map[string]string{"session": sid, "code": testCode}); errCode(err) != "session_busy" {
		t.Errorf("busy session: %v", err)
	}
}
