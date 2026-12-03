package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

func TestParseIntercom(t *testing.T) {
	var body map[string]json.RawMessage
	raw := `{"other": [
	  {"id": 5, "description": "Tür", "kind": "intercom_handset_video", "device_id": "abc", "battery_life": 150, "subscribed": true, "alerts": {"connection": "offline"}},
	  {"id": 6, "description": "Garage", "kind": "intercom_handset_audio", "battery_life": null, "firmware_version": "1.0"},
	  {"id": 7, "description": "ONVIF", "kind": "onvif_camera"},
	  {"id": 8, "description": "Opener", "kind": "3rd_party_garage_door_opener"}
	]}`
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	got := parseDevices(body)
	if len(got) != 2 || got[0].Name != "Garage" || got[1].Name != "Tür" {
		t.Fatalf("devices: %+v", got)
	}
	for _, d := range got {
		if d.Class != classIntercom {
			t.Errorf("class %q", d.Class)
		}
	}
	tuer := got[1]
	if tuer.Battery != nil {
		t.Errorf("battery 150 %% accepted: %v", *tuer.Battery)
	}
	if tuer.Online == nil || *tuer.Online || tuer.Subscribed == nil || !*tuer.Subscribed {
		t.Errorf("online/subscribed: %+v", tuer)
	}
	if modelOf(tuer) != "Intercom Video" || modelOf(got[0]) != "Intercom" {
		t.Errorf("models %q %q", modelOf(tuer), modelOf(got[0]))
	}
}

func TestBuildIntercomDevice(t *testing.T) {
	bat := 40.0
	d := ringDevice{ID: 5, Name: "Tür", Kind: "intercom_handset_audio", Class: classIntercom, Firmware: "2.0", Battery: &bat}
	want := map[string]struct{ typ, hint string }{
		"online": {pluginsdk.TypeBinarySensor, "connectivity"}, "battery": {pluginsdk.TypeSensor, "battery"},
		"wifi": {pluginsdk.TypeSensor, ""}, "unlock": {pluginsdk.TypeButton, ""}, "ding": {pluginsdk.TypeEvent, ""},
		"last_ding": {pluginsdk.TypeSensor, "timestamp"}, "firmware": {pluginsdk.TypeSensor, ""},
	}
	for _, loc := range []string{"de", "en"} {
		dev := buildDevice(d, loc)
		if len(dev.Capabilities) != len(want) {
			t.Fatalf("%s: %d capabilities", loc, len(dev.Capabilities))
		}
		for _, c := range dev.Capabilities {
			w, ok := want[c.Key]
			if !ok || c.Type != w.typ || c.DisplayHint != w.hint || c.Name == "" {
				t.Errorf("%s %s: %+v", loc, c.Key, c)
			}
			if c.Key == "firmware" && !c.Diagnostic {
				t.Error("firmware is not diagnostic")
			}
			if c.Key == "unlock" && c.Attributes["security_relevant"] != true {
				t.Error("door release is not marked security relevant")
			}
		}
	}
	de, en := buildDevice(d, "de"), buildDevice(d, "en")
	names := func(dev pluginsdk.Device, key string) string {
		for _, c := range dev.Capabilities {
			if c.Key == key {
				return c.Name
			}
		}
		return ""
	}
	if names(de, "unlock") != "Tür öffnen" || names(en, "unlock") != "Open door" ||
		names(de, "ding") != "Es hat geklingelt" || names(en, "ding") != "Someone rang" {
		t.Error("names")
	}
	// Without battery and firmware neither capability exists.
	d.Battery, d.Firmware = nil, ""
	for _, c := range buildDevice(d, "de").Capabilities {
		if c.Key == "battery" || c.Key == "firmware" {
			t.Errorf("unexpected %s", c.Key)
		}
	}
}

func TestIntercomRoundStates(t *testing.T) {
	e := started(t)
	d, ok := e.out.deviceByID("ring-555")
	if !ok || d.Manufacturer != "Ring" || d.Model != "Intercom" {
		t.Fatalf("device: %+v", d)
	}
	for id, want := range map[string]map[string]any{
		"555/online": {"on": true}, "555/battery": {"value": 64.0}, "555/firmware": {"value": "2.0.9"},
	} {
		st := e.out.state(id)
		if st.avail != pluginsdk.Available {
			t.Errorf("%s: %+v", id, st)
		}
		for k, v := range want {
			if st.reported[k] != v {
				t.Errorf("%s: %v", id, st.reported)
			}
		}
	}
	if st := e.out.state("555/last_ding"); st.avail == pluginsdk.Available {
		t.Errorf("last ding without a ding: %+v", st)
	}
	// Not yet subscribed: asked once, not on every round.
	e.runner(t).round(e.ctx)
	e.runner(t).round(e.ctx)
	if n := e.f.requests("POST /clients_api/doorbots/555/subscribe"); n != 1 {
		t.Errorf("%d subscribe requests", n)
	}
	// No ONVIF camera, no other devices.
	if _, ok := e.out.deviceByID("ring-556"); ok {
		t.Error("ONVIF camera reported")
	}
}

func TestIntercomUnlockRequest(t *testing.T) {
	e := started(t)
	if err := e.h.Command(e.ctx, "555/unlock", "press", nil); err != nil {
		t.Fatal(err)
	}
	if e.f.requests("PUT /commands/v1/devices/555/device_rpc") != 1 {
		t.Fatalf("requests: %v", e.f.reqs)
	}
	b, _ := json.Marshal(e.f.rpcBodies[0])
	want := `{"command_name":"device_rpc","request":{"jsonrpc":"2.0","method":"unlock_door","params":{"door_id":0,"user_id":0}}}`
	if string(b) != want {
		t.Errorf("body %s", b)
	}
	if !strings.HasPrefix(e.f.rpcAuth[0], "Bearer access-") {
		t.Error("no bearer token")
	}
	// The state is read again right after the command.
	if n := e.f.requests("GET /clients_api/ring_devices"); n < 2 {
		t.Errorf("%d device reads", n)
	}
}

func TestIntercomUnlockErrors(t *testing.T) {
	e := started(t)
	// An expired access token is refreshed once and the unlock goes through.
	e.f.expireAccess()
	if err := e.h.Command(e.ctx, "555/unlock", "press", nil); err != nil {
		t.Fatalf("after refresh: %v", err)
	}
	if e.f.refreshes < 1 || len(e.f.rpcBodies) != 1 || e.f.rpcAuth[0] == "Bearer expired" {
		t.Errorf("refreshes %d, rpc %d", e.f.refreshes, len(e.f.rpcBodies))
	}
	for _, tc := range []struct {
		status int
		code   string
	}{{403, "cloud_error"}, {400, "cloud_error"}, {500, "cloud_error"}, {404, "unavailable"}, {429, "rate_limited"}} {
		e.f.mu.Lock()
		e.f.rpcStatus = tc.status
		e.f.mu.Unlock()
		err := e.h.Command(e.ctx, "555/unlock", "press", nil)
		if tc.code == "unavailable" {
			if err != pluginsdk.ErrUnavailable {
				t.Errorf("%d: %v", tc.status, err)
			}
			continue
		}
		if errCode(err) != tc.code {
			t.Errorf("%d: %v", tc.status, err)
		}
	}
	e.f.mu.Lock()
	e.f.rpcStatus = 0
	e.f.mu.Unlock()
	if code := errCode(e.h.Command(e.ctx, "555/unlock", "turn_on", nil)); code != "unsupported_command" {
		t.Errorf("wrong command: %s", code)
	}
	n := len(e.f.rpcBodies)
	// A revoked sign-in is an auth problem and sends nothing.
	e.f.revoke()
	if code := errCode(e.h.Command(e.ctx, "555/unlock", "press", nil)); code != "auth_failed" {
		t.Errorf("revoked: %s", code)
	}
	if len(e.f.rpcBodies) != n {
		t.Error("an RPC was sent with a revoked sign-in")
	}
}

func TestIntercomOffline(t *testing.T) {
	e := started(t)
	e.f.mu.Lock()
	e.f.devices["other"] = []any{map[string]any{"id": 555, "description": "Zugang", "kind": "intercom_handset_audio",
		"battery_life": 20, "alerts": map[string]any{"connection": "offline"}}}
	e.f.mu.Unlock()
	e.runner(t).round(e.ctx)
	if st := e.out.state("555/online"); st.reported["on"] != false || st.avail != pluginsdk.Available {
		t.Errorf("online: %+v", st)
	}
	if st := e.out.state("555/unlock"); st.avail != pluginsdk.Unavailable || st.reason == "" {
		t.Errorf("unlock: %+v", st)
	}
	before := len(e.f.rpcBodies)
	if err := e.h.Command(e.ctx, "555/unlock", "press", nil); err != pluginsdk.ErrUnavailable {
		t.Errorf("offline unlock: %v", err)
	}
	if len(e.f.rpcBodies) != before {
		t.Error("RPC sent to an offline intercom")
	}
	// Gone from the account: capabilities unavailable.
	e.f.mu.Lock()
	e.f.devices["other"] = []any{}
	e.f.mu.Unlock()
	e.runner(t).round(e.ctx)
	if st := e.out.state("555/unlock"); st.avail != pluginsdk.Unavailable {
		t.Errorf("gone: %+v", st)
	}
}

func historyDing(id int64, at time.Time) map[string]any {
	return map[string]any{"id": id, "kind": "ding", "created_at": at.UTC().Format(time.RFC3339)}
}

func TestIntercomDingFromHistory(t *testing.T) {
	e := started(t)
	r := e.runner(t)
	old := time.Now().Add(-2 * time.Hour)
	e.f.mu.Lock()
	e.f.history = map[int64][]any{555: {historyDing(900, old), map[string]any{"id": 901, "kind": "motion", "created_at": old.UTC().Format(time.RFC3339)}}}
	e.f.mu.Unlock()
	r.eventRound(e.ctx) // seeds
	if _, ok := e.out.states["555/ding"]; ok {
		t.Fatal("an old ding was reported as event")
	}
	last := e.out.state("555/last_ding")
	if last.avail != pluginsdk.Available || last.reported["value"] != old.UTC().Format(time.RFC3339) {
		t.Errorf("last ding after seeding: %+v", last)
	}
	// New ding: one event, last ding updated.
	now := time.Now().Add(-5 * time.Second)
	e.f.mu.Lock()
	e.f.history[555] = append([]any{historyDing(902, now), map[string]any{"id": 903, "kind": "motion", "created_at": now.UTC().Format(time.RFC3339)}}, e.f.history[555]...)
	e.f.mu.Unlock()
	r.eventRound(e.ctx)
	ding := e.out.state("555/ding")
	if ding.reported["event"] != "press" || ding.reported["seq"] == nil {
		t.Fatalf("ding: %+v", ding)
	}
	if _, ok := e.out.states["555/motion"]; ok {
		t.Error("an intercom has no motion event")
	}
	if v := e.out.state("555/last_ding").reported["value"]; v != now.UTC().Format(time.RFC3339) {
		t.Errorf("last ding %v", v)
	}
	seq := ding.reported["seq"]
	// Dedup: the same entry again, and the same ding arriving via dings/active.
	r.eventRound(e.ctx)
	e.f.mu.Lock()
	e.f.dings = []map[string]any{{"id": 902, "kind": "ding", "doorbot_id": 555}}
	e.f.mu.Unlock()
	r.eventRound(e.ctx)
	if e.out.state("555/ding").reported["seq"] != seq {
		t.Error("the same ding was reported twice")
	}
	// A ding only in dings/active (new ID) is reported too.
	e.f.mu.Lock()
	e.f.dings = []map[string]any{{"id": 950, "kind": "ding", "doorbot_id": 555}}
	e.f.mu.Unlock()
	r.eventRound(e.ctx)
	if e.out.state("555/ding").reported["seq"].(float64) <= seq.(float64) {
		t.Error("dings/active ding missing")
	}
	// A stale entry that appears later (older than ten minutes) is no event.
	seq2 := e.out.state("555/ding").reported["seq"]
	e.f.mu.Lock()
	e.f.history[555] = append(e.f.history[555], historyDing(960, time.Now().Add(-time.Hour)))
	e.f.mu.Unlock()
	r.eventRound(e.ctx)
	if e.out.state("555/ding").reported["seq"] != seq2 {
		t.Error("stale ding reported")
	}
	// The last ding time is shown again after a round.
	r.round(e.ctx)
	if e.out.state("555/last_ding").avail != pluginsdk.Available {
		t.Error("last ding lost")
	}
}

func TestIntercomHistoryErrorsAreQuiet(t *testing.T) {
	e := started(t)
	r := e.runner(t)
	e.f.revoke()
	r.eventRound(e.ctx) // must not panic or report events
	if _, ok := e.out.states["555/ding"]; ok {
		t.Error("event after a failed history call")
	}
}

func TestIntercomSecretsNeverLeak(t *testing.T) {
	e := started(t)
	r := e.runner(t)
	_ = e.h.Command(e.ctx, "555/unlock", "press", nil)
	e.f.mu.Lock()
	e.f.rpcStatus = 403
	e.f.mu.Unlock()
	err := e.h.Command(e.ctx, "555/unlock", "press", nil)
	e.f.revoke()
	r.round(e.ctx)
	all := []string{}
	if err != nil {
		all = append(all, err.Error())
	}
	all = append(all, e.out.logLines()...)
	for id, st := range e.out.states {
		b, _ := json.Marshal(st)
		all = append(all, id+string(b))
	}
	joined := strings.Join(all, "\n")
	for _, sec := range []string{testPassword, "access-", "refresh-", "Bearer", "unlock_door"} {
		if strings.Contains(joined, sec) {
			t.Errorf("%q appears in errors, logs or states", sec)
		}
	}
}
