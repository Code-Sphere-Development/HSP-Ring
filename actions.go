package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const (
	sessionTTL      = 10 * time.Minute
	maxLoginSession = 4
	maxCodeTries    = 5
)

var codeRe = regexp.MustCompile(`^[0-9]{4,10}$`)

// loginSession is a sign-in in progress or just finished. It lives in memory
// only. The password is kept just until the sign-in succeeded (Ring needs it
// again together with the 2FA code) and dropped right after; the tokens are
// never part of an action result.
type loginSession struct {
	email    string
	password string
	hardware string
	api      *ringAPI
	ses      *session
	devices  []ringDevice
	expires  time.Time
	tries    int  // code attempts reserved so far (guarded by handler.mu)
	busy     bool // a request for this session is running (guarded by handler.mu)
}

// Action serves the admin actions of plugin.yaml. No result contains a
// password or a token.
func (h *handler) Action(ctx context.Context, action string, payload json.RawMessage) (json.RawMessage, error) {
	switch action {
	case "status":
		return h.actionList()
	case "list":
		return h.actionList()
	case "refresh":
		h.mu.Lock()
		rs := make([]*runner, 0, len(h.runners))
		for _, r := range h.runners {
			rs = append(rs, r)
		}
		h.mu.Unlock()
		if len(rs) == 0 {
			return nil, pluginsdk.Errorf("not_configured", "no account is connected")
		}
		for _, r := range rs {
			r.poke()
		}
		return json.RawMessage(`{}`), nil
	case "login":
		return h.actionLogin(ctx, payload)
	case "login_code":
		return h.actionLoginCode(ctx, payload)
	case "account_devices":
		return h.actionAccountDevices(ctx, payload)
	case "add":
		return h.actionAdd(ctx, payload)
	case "remove":
		return h.actionRemove(payload)
	case "remove_account":
		return h.actionRemoveAccount(payload)
	}
	return nil, pluginsdk.Errorf("unknown_action", "unknown action %q", action)
}

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// apiError maps a Ring error to the error code of the page.
func apiError(err error) error {
	var te *twoFactorError
	switch {
	case errors.Is(err, errLogin):
		return pluginsdk.Errorf("login_failed", "the account or password was not accepted")
	case errors.Is(err, errCodeInvalid):
		return pluginsdk.Errorf("code_invalid", "the verification code was not accepted")
	case errors.Is(err, errRevoked):
		return pluginsdk.Errorf("auth_failed", "the Ring sign-in is no longer valid")
	case errors.Is(err, errRateLimited):
		return pluginsdk.Errorf("rate_limited", "Ring is rate limiting the requests")
	case errors.As(err, &te):
		return pluginsdk.Errorf("code_required", "a verification code is required")
	}
	return pluginsdk.Errorf("cloud_error", "Ring is unreachable or answered unexpectedly")
}

// deviceItem is a device of an account as the page sees it.
type deviceItem struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Model string `json:"model"`
	Class string `json:"class"`
	Known bool   `json:"known"`
}

func items(list []ringDevice, known func(int64) bool) []deviceItem {
	out := make([]deviceItem, 0, len(list))
	for _, d := range list {
		out = append(out, deviceItem{ID: d.ID, Name: d.Name, Model: modelOf(d), Class: d.Class, Known: known(d.ID)})
	}
	return out // parseDevices sorted them by name
}

func (h *handler) pruneLoginLocked(now time.Time) {
	for id, s := range h.login {
		if now.After(s.expires) {
			delete(h.login, id)
		}
	}
	for len(h.login) >= maxLoginSession {
		oldest, first := "", true
		for id, s := range h.login {
			if first || s.expires.Before(h.login[oldest].expires) {
				oldest, first = id, false
			}
		}
		delete(h.login, oldest)
	}
}

func (h *handler) actionLogin(ctx context.Context, payload json.RawMessage) (json.RawMessage, error) {
	var p struct{ Email, Password string }
	if json.Unmarshal(payload, &p) != nil {
		return nil, pluginsdk.Errorf("invalid_args", "email and password are required")
	}
	email := cleanEmail(p.Email)
	if email == "" || p.Password == "" || len(p.Password) > 256 {
		return nil, pluginsdk.Errorf("invalid_args", "email and password are required")
	}
	hardware := newHardwareID()
	if accts, err := h.store.load(); err == nil { // the same account keeps its hardware ID: no new "device" at Ring
		for _, e := range accts {
			if e.ID == accountID(email) {
				hardware = e.Hardware
			}
		}
	}
	ls := &loginSession{email: email, password: p.Password, hardware: hardware, api: h.newAPI(hardware), expires: time.Now().Add(sessionTTL)}
	p.Password = ""
	return h.signIn(ctx, ls, "")
}

func (h *handler) actionLoginCode(ctx context.Context, payload json.RawMessage) (json.RawMessage, error) {
	var p struct{ Session, Code string }
	if json.Unmarshal(payload, &p) != nil || p.Session == "" {
		return nil, pluginsdk.Errorf("invalid_args", "session and code are required")
	}
	code := strings.ReplaceAll(strings.TrimSpace(p.Code), " ", "")
	if !codeRe.MatchString(code) {
		return nil, pluginsdk.Errorf("invalid_code", "the verification code has digits only")
	}
	// Reserve the attempt atomically before Ring is asked: a concurrent
	// request for the same session is rejected, and the cap cannot be
	// bypassed by parallel calls.
	h.mu.Lock()
	ls := h.login[p.Session]
	if ls != nil && ls.password == "" {
		ls = nil // already signed in: nothing to confirm (the session stays for "add")
	} else if ls != nil && (time.Now().After(ls.expires) || ls.tries >= maxCodeTries) {
		delete(h.login, p.Session)
		ls = nil
	}
	if ls != nil && ls.busy {
		h.mu.Unlock()
		return nil, pluginsdk.Errorf("session_busy", "another request for this sign-in is running")
	}
	if ls != nil {
		ls.busy = true
		ls.tries++
	}
	h.mu.Unlock()
	if ls == nil {
		return nil, pluginsdk.Errorf("session_expired", "the sign-in has expired: sign in again")
	}
	return h.signIn(ctx, ls, code, p.Session)
}

// signIn runs the password grant (with the 2FA code in the second step) and,
// on success, lists the account's devices.
func (h *handler) signIn(ctx context.Context, ls *loginSession, code string, id ...string) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	sid := ""
	if len(id) > 0 {
		sid = id[0]
	}
	ts, err := ls.api.passwordGrant(ctx, ls.email, ls.password, code)
	var te *twoFactorError
	if errors.As(err, &te) {
		if sid == "" {
			sid = randomID()
			h.mu.Lock()
			h.pruneLoginLocked(time.Now())
			h.login[sid] = ls
			h.mu.Unlock()
		} else {
			h.mu.Lock()
			ls.busy = false
			h.mu.Unlock()
		}
		return json.Marshal(map[string]any{"status": "2fa_required", "session": sid, "method": te.State, "phone": te.Phone})
	}
	if err != nil {
		h.mu.Lock()
		if sid != "" {
			ls.busy = false
			if !errors.Is(err, errCodeInvalid) || ls.tries >= maxCodeTries {
				delete(h.login, sid)
			}
		}
		h.mu.Unlock()
		return nil, apiError(err)
	}
	ses := newSession(ls.api, ts, nil)
	list, err := fetchDevicesOf(ctx, ses)
	h.mu.Lock()
	ls.password = "" // not needed any more; never stored
	if sid != "" {
		ls.busy = false
	}
	if err != nil {
		if sid != "" {
			delete(h.login, sid)
		}
		h.mu.Unlock()
		return nil, apiError(err)
	}
	ls.ses, ls.devices = ses, list
	ls.expires = time.Now().Add(sessionTTL)
	if sid == "" {
		sid = randomID()
		h.pruneLoginLocked(time.Now())
		h.login[sid] = ls
	}
	h.mu.Unlock()
	known := h.knownIn(accountID(ls.email))
	return json.Marshal(map[string]any{"status": "ok", "session": sid, "account": accountID(ls.email), "email": ls.email, "devices": items(list, known)})
}

func fetchDevicesOf(ctx context.Context, s *session) ([]ringDevice, error) {
	var body map[string]json.RawMessage
	if err := s.call(ctx, "GET", "/ring_devices", nil, &body); err != nil {
		return nil, err
	}
	return parseDevices(body), nil
}

// knownIn says whether a device is already added to the account.
func (h *handler) knownIn(acct string) func(int64) bool {
	entries, _ := h.store.load()
	return func(id int64) bool {
		for _, e := range entries {
			if e.ID == acct && e.has(id) {
				return true
			}
		}
		return false
	}
}

func (h *handler) actionAccountDevices(ctx context.Context, payload json.RawMessage) (json.RawMessage, error) {
	var p struct{ Account string }
	if json.Unmarshal(payload, &p) != nil || p.Account == "" {
		return nil, pluginsdk.Errorf("invalid_args", "account is required")
	}
	h.mu.Lock()
	r := h.runners[p.Account]
	h.mu.Unlock()
	if r == nil {
		return nil, pluginsdk.Errorf("not_found", "no such account")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	list, err := fetchDevicesOf(ctx, r.ses)
	if err != nil {
		return nil, apiError(err)
	}
	return json.Marshal(map[string]any{"account": p.Account, "email": r.email, "devices": items(list, h.knownIn(p.Account))})
}

// actionAdd adds devices of a fresh sign-in (session) or of a connected
// account (account). Nothing to type: IDs and names come from Ring.
func (h *handler) actionAdd(ctx context.Context, payload json.RawMessage) (json.RawMessage, error) {
	var p struct {
		Session, Account string
		IDs              []int64 `json:"ids"`
		All              bool    `json:"all"`
	}
	if json.Unmarshal(payload, &p) != nil || (p.Session == "") == (p.Account == "") || (!p.All && len(p.IDs) == 0) {
		return nil, pluginsdk.Errorf("invalid_args", "session or account, and ids or all are required")
	}
	var (
		entry   accountEntry
		listing []ringDevice
		fresh   *loginSession
		done    bool
	)
	if p.Session != "" {
		// Take the session: a concurrent add for it finds nothing. It is put
		// back if adding fails, so the user need not sign in again.
		h.mu.Lock()
		fresh = h.login[p.Session]
		if fresh != nil && (time.Now().After(fresh.expires) || fresh.ses == nil || fresh.busy) {
			if time.Now().After(fresh.expires) {
				delete(h.login, p.Session)
			}
			fresh = nil
		}
		if fresh != nil {
			delete(h.login, p.Session)
			listing = fresh.devices
			entry = accountEntry{ID: accountID(fresh.email), Email: fresh.email, Hardware: fresh.hardware, Refresh: fresh.ses.refreshToken()}
		}
		h.mu.Unlock()
		if fresh == nil {
			return nil, pluginsdk.Errorf("session_expired", "the sign-in has expired: sign in again")
		}
		defer func() {
			if !done {
				h.mu.Lock()
				h.login[p.Session] = fresh
				h.mu.Unlock()
			}
		}()
	} else {
		h.mu.Lock()
		r := h.runners[p.Account]
		h.mu.Unlock()
		if r == nil {
			return nil, pluginsdk.Errorf("not_found", "no such account")
		}
		var err error
		if listing, err = fetchDevicesOf(ctx, r.ses); err != nil {
			return nil, apiError(err)
		}
		entries, _ := h.store.load()
		for _, e := range entries {
			if e.ID == p.Account {
				entry = e
			}
		}
		if entry.ID == "" {
			return nil, pluginsdk.Errorf("not_found", "no such account")
		}
		entry.Refresh = r.ses.refreshToken()
	}
	want := map[int64]bool{}
	for _, id := range p.IDs {
		want[id] = true
	}
	var added []string
	for _, d := range listing {
		if (p.All || want[d.ID]) && !entry.has(d.ID) {
			entry.Devices = append(entry.Devices, deviceRef{ID: d.ID, Name: d.Name})
			added = append(added, d.Name)
		}
	}
	if len(added) == 0 {
		return nil, pluginsdk.Errorf("no_devices", "there is nothing new to add")
	}
	if err := h.store.put(entry); err != nil {
		return nil, pluginsdk.Errorf("storage_error", "saving failed: %v", err)
	}
	h.mu.Lock()
	h.startRunnerLocked(entry) // a new runner: it starts from the newest refresh token
	done = true
	h.mu.Unlock()
	return json.Marshal(map[string]any{"account": entry.ID, "added": added})
}

// listItem is a device in the overview.
type listItem struct {
	Account string   `json:"account"`
	Email   string   `json:"email"`
	ID      int64    `json:"id"`
	Name    string   `json:"name"`
	Model   string   `json:"model"`
	Class   string   `json:"class"`
	Online  *bool    `json:"online"`
	Battery *float64 `json:"battery"`
}

func (h *handler) actionList() (json.RawMessage, error) {
	entries, err := h.store.load()
	if err != nil {
		return nil, pluginsdk.Errorf("storage_error", "the saved accounts cannot be read")
	}
	type acct struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		State string `json:"state"` // ok, auth, cloud or starting
	}
	accounts := []acct{}
	devices := []listItem{}
	h.mu.Lock()
	for _, e := range entries {
		a := acct{ID: e.ID, Email: e.Email, State: "starting"}
		r := h.runners[e.ID]
		if r != nil {
			r.mu.Lock()
			switch {
			case r.failure != "":
				a.State = r.failure
			case len(r.devs) > 0:
				a.State = "ok"
			}
			r.mu.Unlock()
		}
		accounts = append(accounts, a)
		for _, d := range e.Devices {
			it := listItem{Account: e.ID, Email: e.Email, ID: d.ID, Name: d.Name}
			if r != nil {
				if rd, ok := r.deviceOf(d.ID); ok {
					it.Name, it.Model, it.Class, it.Online, it.Battery = rd.Name, modelOf(rd), rd.Class, rd.Online, rd.Battery
				}
			}
			devices = append(devices, it)
		}
	}
	h.mu.Unlock()
	sort.Slice(devices, func(i, j int) bool {
		a, b := strings.ToLower(devices[i].Name), strings.ToLower(devices[j].Name)
		if a != b {
			return a < b
		}
		return devices[i].ID < devices[j].ID
	})
	return json.Marshal(map[string]any{"accounts": accounts, "devices": devices})
}

func (h *handler) actionRemove(payload json.RawMessage) (json.RawMessage, error) {
	var p struct {
		Account string
		ID      int64
	}
	if json.Unmarshal(payload, &p) != nil || p.Account == "" || p.ID <= 0 {
		return nil, pluginsdk.Errorf("invalid_args", "account and id are required")
	}
	entries, err := h.store.load()
	if err != nil {
		return nil, pluginsdk.Errorf("storage_error", "the saved accounts cannot be read")
	}
	var entry *accountEntry
	for i := range entries {
		if entries[i].ID == p.Account && entries[i].has(p.ID) {
			entry = &entries[i]
		}
	}
	if entry == nil {
		return nil, pluginsdk.Errorf("not_found", "no such device")
	}
	rest := entry.Devices[:0:0]
	name := ""
	for _, d := range entry.Devices {
		if d.ID == p.ID {
			name = d.Name
			continue
		}
		rest = append(rest, d)
	}
	h.mu.Lock()
	r := h.runners[p.Account]
	h.mu.Unlock()
	if len(rest) == 0 {
		return h.dropAccount(entry.ID, name)
	}
	entry.Devices = rest
	if err := h.store.put(*entry); err != nil {
		return nil, pluginsdk.Errorf("storage_error", "saving failed")
	}
	if r != nil {
		r.removeDevice(p.ID)
	}
	return json.Marshal(map[string]any{"name": name})
}

func (h *handler) dropAccount(id, name string) (json.RawMessage, error) {
	if err := h.store.delete(id); err != nil {
		return nil, pluginsdk.Errorf("storage_error", "saving failed")
	}
	h.mu.Lock()
	r := h.runners[id]
	h.stopRunnerLocked(id)
	h.mu.Unlock()
	if r != nil {
		r.removeAll()
	}
	return json.Marshal(map[string]any{"name": name, "account_removed": true})
}

func (h *handler) actionRemoveAccount(payload json.RawMessage) (json.RawMessage, error) {
	var p struct{ Account string }
	if json.Unmarshal(payload, &p) != nil || p.Account == "" {
		return nil, pluginsdk.Errorf("invalid_args", "account is required")
	}
	entries, _ := h.store.load()
	for _, e := range entries {
		if e.ID == p.Account {
			return h.dropAccount(e.ID, e.Email)
		}
	}
	return nil, pluginsdk.Errorf("not_found", "no such account")
}
