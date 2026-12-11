package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const (
	testEmail    = "Anna@Example.com"
	testPassword = "s3cret-Passw0rd!"
	testCode     = "123456"
)

var jpegBytes = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F', 0xFF, 0xD9}

// fakeWrite is one settings write the fake received.
type fakeWrite struct {
	Method, Path, ContentType, Body string
}

// fakeRing is a loopback stand-in for the Ring OAuth and REST endpoints.
type fakeRing struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	needs2FA   bool
	seq        int
	access     string // the one valid access token
	refresh    string // the one valid refresh token (Ring rotates them)
	phone      string
	hardware   map[string]bool
	reqs       []string
	devices    map[string]any
	dings      []map[string]any
	wifi       map[int64]float64
	apiStatus  int // status for ring_devices (0: normal)
	oauthState int // status for every oauth call (0: normal)
	snapStatus int
	snapshot   []byte
	grants     int
	refreshes  int

	history     map[int64][]any // doorbots/<id>/history
	rpcStatus   int             // status for device_rpc (0: normal)
	rpcBodies   []map[string]any
	rpcAuth     []string
	healthBody  string           // raw health answer for every device (overrides wifi/wifiCat)
	wifiCat     map[int64]string // latest_signal_category of the health answer
	writes      []fakeWrite      // settings writes
	writeStatus int              // status for settings writes (0: normal)
	rpcFailOnce int              // answer the next n device_rpc calls with 401 although the token is valid
}

func newFakeRing(t *testing.T) *fakeRing {
	t.Helper()
	f := &fakeRing{t: t, needs2FA: true, phone: "+49xxxxxx89", hardware: map[string]bool{}, wifi: map[int64]float64{},
		snapshot: jpegBytes, devices: map[string]any{
			"doorbots": []any{map[string]any{"id": 111, "description": "Haustür", "kind": "lpd_v4", "device_id": "aabbccddeeff", "battery_life": "87",
				"firmware_version": "1.2.3", "alerts": map[string]any{"connection": "online"}}},
			"stickup_cams": []any{map[string]any{"id": 222, "description": "Garage", "kind": "hp_cam_v1", "battery_life": nil, "led_status": "off",
				"siren_status": map[string]any{"seconds_remaining": 0}, "alerts": map[string]any{"connection": "online"}}},
			"chimes": []any{map[string]any{"id": 333, "description": "Flur", "kind": "chime_pro", "alerts": map[string]any{"connection": "online"}}},
			"other": []any{
				map[string]any{"id": 555, "description": "Zugang", "kind": "intercom_handset_audio", "device_id": "112233445566", "battery_life": 64,
					"firmware_version": "2.0.9", "subscribed": false, "alerts": map[string]any{"connection": "online"}},
				map[string]any{"id": 556, "description": "NAS Cam", "kind": "onvif_camera"},
			},
			"base_stations":       []any{map[string]any{"id": 444, "description": "Alarm"}},
			"authorized_doorbots": []any{},
		}}
	f.wifi[111] = -61
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRing) issue() map[string]any {
	f.seq++
	f.access, f.refresh = fmt.Sprintf("access-%d", f.seq), fmt.Sprintf("refresh-%d", f.seq)
	return map[string]any{"access_token": f.access, "refresh_token": f.refresh, "expires_in": 3600, "scope": "client", "token_type": "Bearer"}
}

// expireAccess makes the current access token invalid (the refresh token stays).
func (f *fakeRing) expireAccess() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.access = "expired"
}

func (f *fakeRing) revoke() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.access, f.refresh = "revoked", "revoked"
}

func (f *fakeRing) requests(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeRing) reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeRing) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, r.Method+" "+r.URL.Path)
	if h := r.Header.Get("hardware_id"); h != "" {
		f.hardware[h] = true
	}
	if r.URL.Path == "/oauth/token" {
		f.oauth(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.access {
		f.reply(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/commands/v1/devices/") && strings.HasSuffix(r.URL.Path, "/device_rpc") {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.rpcBodies = append(f.rpcBodies, b)
		f.rpcAuth = append(f.rpcAuth, r.Header.Get("Authorization"))
		if r.Method != http.MethodPut {
			f.reply(w, 405, map[string]any{})
			return
		}
		if f.rpcStatus != 0 {
			f.reply(w, f.rpcStatus, map[string]any{"error": "x"})
			return
		}
		f.reply(w, 200, map[string]any{"result": map[string]any{}})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/devices/v1/devices/") && strings.HasSuffix(r.URL.Path, "/settings") ||
		r.Method == http.MethodPut && strings.Count(r.URL.Path, "/") == 3 && strings.HasPrefix(r.URL.Path, "/clients_api/doorbots/") {
		if strings.HasPrefix(r.URL.Path, "/clients_api/") && r.URL.Query().Get("api_version") != apiVersion {
			f.t.Errorf("%s: api_version missing", r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		f.writes = append(f.writes, fakeWrite{r.Method, r.URL.Path, r.Header.Get("Content-Type"), string(b)})
		if f.writeStatus != 0 {
			f.reply(w, f.writeStatus, map[string]any{"error": "x"})
			return
		}
		f.reply(w, 200, map[string]any{})
		return
	}
	if r.URL.Query().Get("api_version") != apiVersion {
		f.t.Errorf("%s: api_version missing", r.URL.Path)
	}
	p := strings.TrimPrefix(r.URL.Path, "/clients_api")
	switch {
	case p == "/ring_devices":
		if f.apiStatus != 0 {
			f.reply(w, f.apiStatus, map[string]any{})
			return
		}
		f.reply(w, 200, f.devices)
	case strings.HasSuffix(p, "/history"):
		var id int64
		_, _ = fmt.Sscanf(strings.TrimPrefix(p, "/doorbots/"), "%d", &id)
		h := f.history[id]
		if h == nil {
			h = []any{}
		}
		f.reply(w, 200, h)
	case p == "/dings/active":
		f.reply(w, 200, f.dings)
	case strings.HasSuffix(p, "/health"):
		var id int64
		_, _ = fmt.Sscanf(p[strings.LastIndex(p[:len(p)-7], "/")+1:], "%d", &id)
		if f.healthBody != "" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(f.healthBody))
			return
		}
		h := map[string]any{}
		v, ok := f.wifi[id]
		if ok {
			h["wifi_signal_strength"] = v
		}
		c, okc := f.wifiCat[id]
		if okc {
			h["latest_signal_category"] = c
		}
		if ok || okc {
			f.reply(w, 200, map[string]any{"device_health": h})
			return
		}
		f.reply(w, 404, map[string]any{})
	case p == "/snapshots/update_all":
		f.reply(w, 200, map[string]any{})
	case strings.HasPrefix(p, "/snapshots/image/"):
		if f.snapStatus != 0 {
			f.reply(w, f.snapStatus, map[string]any{})
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(f.snapshot)
	default:
		f.reply(w, 200, map[string]any{}) // controls: floodlight_light_on, siren_on, play_sound …
	}
}

func (f *fakeRing) oauth(w http.ResponseWriter, r *http.Request) {
	if f.oauthState != 0 {
		f.reply(w, f.oauthState, map[string]any{"error": "x"})
		return
	}
	var b map[string]string
	_ = json.NewDecoder(r.Body).Decode(&b)
	if b["client_id"] != clientID || r.Header.Get("hardware_id") == "" {
		f.t.Errorf("oauth request lacks client_id or hardware_id: %v", b)
	}
	switch b["grant_type"] {
	case "password":
		f.grants++
		if !strings.EqualFold(b["username"], testEmail) || b["password"] != testPassword {
			f.reply(w, 401, map[string]any{"error": "access_denied", "error_description": "invalid user credentials"})
			return
		}
		if f.needs2FA {
			code := r.Header.Get("2fa-code")
			if code == "" {
				f.reply(w, 412, map[string]any{"error": "Verification Code is required", "tsv_state": "sms", "phone": f.phone})
				return
			}
			if code != testCode {
				f.reply(w, 400, map[string]any{"error": "invalid_grant"})
				return
			}
		}
		f.reply(w, 200, f.issue())
	case "refresh_token":
		f.refreshes++
		if b["refresh_token"] != f.refresh {
			f.reply(w, 400, map[string]any{"error": "invalid_grant"})
			return
		}
		f.reply(w, 200, f.issue())
	default:
		f.reply(w, 400, map[string]any{"error": "unsupported_grant_type"})
	}
}

// --- sink ----------------------------------------------------------------

type stateRec struct {
	avail    pluginsdk.Availability
	reason   string
	reported map[string]any
}

type fakeSink struct {
	mu      sync.Mutex
	devices []pluginsdk.Device
	removed []string
	states  map[string]stateRec
	history []string
	logs    []string
}

func newFakeSink() *fakeSink { return &fakeSink{states: map[string]stateRec{}} }

func (s *fakeSink) UpsertDevice(d pluginsdk.Device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.devices = append(s.devices, d)
	return nil
}

func (s *fakeSink) RemoveDevice(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removed = append(s.removed, id)
	return nil
}

func (s *fakeSink) StateWithReason(id string, a pluginsdk.Availability, reason string, rep any) error {
	var m map[string]any
	if rep != nil {
		b, _ := json.Marshal(rep)
		_ = json.Unmarshal(b, &m)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[id] = stateRec{a, reason, m}
	s.history = append(s.history, id)
	return nil
}

func (s *fakeSink) Logf(level, format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs = append(s.logs, level+": "+fmt.Sprintf(format, args...))
}

func (s *fakeSink) state(id string) stateRec {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.states[id]
}

func (s *fakeSink) logLines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.logs...)
}

func (s *fakeSink) upserts(ext string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, d := range s.devices {
		if d.ExternalID == ext {
			n++
		}
	}
	return n
}

func (s *fakeSink) deviceByID(ext string) (pluginsdk.Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.devices) - 1; i >= 0; i-- {
		if s.devices[i].ExternalID == ext {
			return s.devices[i], true
		}
	}
	return pluginsdk.Device{}, false
}

// --- handler -------------------------------------------------------------

func durationPtr(d time.Duration) *time.Duration { return &d }

type env struct {
	h    *handler
	f    *fakeRing
	out  *fakeSink
	dir  string
	ctx  context.Context
	stop context.CancelFunc
}

// newEnv starts a handler against a fake Ring in manual mode (no loops).
func newEnv(t *testing.T) *env {
	t.Helper()
	f := newFakeRing(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	dir := t.TempDir()
	none := durationPtr(0)
	h := &handler{oauthURL: f.srv.URL, apiURL: f.srv.URL, dataDir: dir, manual: true, settle: none, snapWait: none}
	out := newFakeSink()
	e := &env{h: h, f: f, out: out, dir: dir, ctx: ctx, stop: cancel}
	if err := h.start(ctx, out, nil); err != nil {
		t.Fatal(err)
	}
	return e
}

// restart simulates a plugin restart with the same data directory.
func (e *env) restart(t *testing.T) {
	t.Helper()
	none := durationPtr(0)
	h := &handler{oauthURL: e.f.srv.URL, apiURL: e.f.srv.URL, dataDir: e.dir, manual: true, settle: none, snapWait: none}
	e.out = newFakeSink()
	e.h = h
	if err := h.start(e.ctx, e.out, nil); err != nil {
		t.Fatal(err)
	}
}

// act runs an action and decodes the JSON result.
func (e *env) act(t *testing.T, action string, payload any) (map[string]any, error) {
	t.Helper()
	b, _ := json.Marshal(payload)
	raw, err := e.h.Action(e.ctx, action, b)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s: result is not an object: %s", action, raw)
	}
	return m, nil
}

func errCode(err error) string {
	if e, ok := err.(*pluginsdk.Error); ok {
		return e.Code
	}
	if err == nil {
		return ""
	}
	return "other:" + err.Error()
}

// signInAndAdd runs the whole add flow (login, 2FA code, add all).
func (e *env) signInAndAdd(t *testing.T) map[string]any {
	t.Helper()
	res, err := e.act(t, "login", map[string]string{"email": testEmail, "password": testPassword})
	if err != nil {
		t.Fatal(err)
	}
	if res["status"] != "2fa_required" {
		t.Fatalf("login: %v", res)
	}
	res, err = e.act(t, "login_code", map[string]string{"session": res["session"].(string), "code": testCode})
	if err != nil {
		t.Fatal(err)
	}
	add, err := e.act(t, "add", map[string]any{"session": res["session"], "all": true})
	if err != nil {
		t.Fatal(err)
	}
	return add
}

func (e *env) runner(t *testing.T) *runner {
	t.Helper()
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	for _, r := range e.h.runners {
		return r
	}
	t.Fatal("no runner")
	return nil
}
