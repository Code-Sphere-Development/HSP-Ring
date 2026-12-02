package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

func started(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.signInAndAdd(t)
	e.runner(t).round(e.ctx)
	return e
}

func TestRoundReportsDevicesAndStates(t *testing.T) {
	e := started(t)
	for _, id := range []string{"ring-111", "ring-222", "ring-333"} {
		if e.out.upserts(id) != 1 {
			t.Errorf("%s upserted %d times", id, e.out.upserts(id))
		}
	}
	checks := map[string]map[string]any{
		"111/online":  {"on": true},
		"111/battery": {"value": 87.0},
		"111/wifi":    {"value": -61.0},
		"222/light":   {"on": false},
		"222/siren":   {"on": false},
	}
	for id, want := range checks {
		st := e.out.state(id)
		if st.avail != pluginsdk.Available {
			t.Errorf("%s: %v", id, st)
		}
		for k, v := range want {
			if st.reported[k] != v {
				t.Errorf("%s: %v want %v", id, st.reported, want)
			}
		}
	}
	// No battery on the wired camera, no base station, no events before they happen.
	if _, ok := e.out.states["222/battery"]; ok {
		t.Error("battery state for a device without battery")
	}
	if _, ok := e.out.states["111/ding"]; ok {
		t.Error("an event state without an event")
	}
	d, _ := e.out.deviceByID("ring-111")
	if d.Model != "Video Doorbell Pro 2" || d.Name != "Haustür" {
		t.Errorf("device %+v", d)
	}
	// A second round with unchanged capabilities does not upsert again.
	e.runner(t).round(e.ctx)
	if e.out.upserts("ring-111") != 1 {
		t.Error("device reported again without a change")
	}
	// Health is cached: one health request per device within five minutes.
	if n := e.f.requests("GET /clients_api/doorbots/111/health"); n != 1 {
		t.Errorf("%d health requests", n)
	}
}

func TestCapabilityChangeIsReportedAgain(t *testing.T) {
	e := started(t)
	// The battery disappears (device now wired): a new capability set.
	e.f.mu.Lock()
	e.f.devices["doorbots"].([]any)[0].(map[string]any)["battery_life"] = nil
	e.f.mu.Unlock()
	e.runner(t).round(e.ctx)
	if e.out.upserts("ring-111") != 2 {
		t.Errorf("upserts: %d", e.out.upserts("ring-111"))
	}
	d, _ := e.out.deviceByID("ring-111")
	if _, ok := capKeys(d)["battery"]; ok {
		t.Error("the battery capability stays")
	}
}

func TestEventsFromDings(t *testing.T) {
	e := started(t)
	r := e.runner(t)
	e.f.mu.Lock()
	e.f.dings = []map[string]any{{"id": 1, "id_str": "100", "kind": "motion", "doorbot_id": 111}}
	e.f.mu.Unlock()
	r.eventRound(e.ctx) // seeds: a ding that was running before the start is not an event
	if _, ok := e.out.states["111/motion"]; ok {
		t.Fatal("a ding from before the start was reported")
	}
	e.f.mu.Lock()
	e.f.dings = append(e.f.dings,
		map[string]any{"id": 2, "id_str": "101", "kind": "ding", "doorbot_id": 111},
		map[string]any{"id": 3, "id_str": "102", "kind": "motion", "doorbot": map[string]any{"id": 222}},
		map[string]any{"id": 4, "id_str": "103", "kind": "on_demand", "doorbot_id": 111},
		map[string]any{"id": 5, "id_str": "104", "kind": "ding", "doorbot_id": 222},   // a camera has no doorbell button
		map[string]any{"id": 6, "id_str": "105", "kind": "motion", "doorbot_id": 999}, // not ours
	)
	e.f.mu.Unlock()
	r.eventRound(e.ctx)
	ding := e.out.state("111/ding")
	if ding.reported["event"] != "press" || ding.reported["seq"] == nil || ding.avail != pluginsdk.Available {
		t.Errorf("ding: %+v", ding)
	}
	if m := e.out.state("222/motion"); m.reported["event"] != "motion" {
		t.Errorf("motion of the camera: %+v", m)
	}
	if _, ok := e.out.states["222/ding"]; ok {
		t.Error("ding on a camera")
	}
	if _, ok := e.out.states["111/motion"]; ok {
		t.Error("the seeded motion was reported later")
	}
	// The same ding again is not a new event; a new ID is, with a rising seq.
	seq1 := ding.reported["seq"].(float64)
	r.eventRound(e.ctx)
	if e.out.state("111/ding").reported["seq"].(float64) != seq1 {
		t.Error("the same ding was reported twice")
	}
	e.f.mu.Lock()
	e.f.dings = append(e.f.dings, map[string]any{"id": 7, "id_str": "106", "kind": "ding", "doorbot_id": 111})
	e.f.mu.Unlock()
	r.eventRound(e.ctx)
	if seq2 := e.out.state("111/ding").reported["seq"].(float64); seq2 <= seq1 {
		t.Errorf("seq %v then %v", seq1, seq2)
	}
}

func TestSeenDingsAreBounded(t *testing.T) {
	e := started(t)
	r := e.runner(t)
	r.eventRound(e.ctx)
	for i := 0; i < maxSeenDings+50; i++ {
		e.f.mu.Lock()
		e.f.dings = []map[string]any{{"id": i + 1, "id_str": fmt.Sprintf("d%d", i), "kind": "motion", "doorbot_id": 111}}
		e.f.mu.Unlock()
		r.eventRound(e.ctx)
	}
	r.mu.Lock()
	n, m := len(r.seen), len(r.seenList)
	r.mu.Unlock()
	if n > maxSeenDings || m > maxSeenDings {
		t.Errorf("%d/%d seen IDs kept", n, m)
	}
}

func TestCommands(t *testing.T) {
	e := started(t)
	h := e.h
	run := func(cap, cmd string) error { return h.Command(e.ctx, cap, cmd, nil) }

	if err := run("222/light", "turn_on"); err != nil {
		t.Fatal(err)
	}
	if e.f.requests("PUT /clients_api/doorbots/222/floodlight_light_on") != 1 {
		t.Error("the light was not switched on")
	}
	if err := run("222/light", "turn_off"); err != nil {
		t.Fatal(err)
	}
	if e.f.requests("PUT /clients_api/doorbots/222/floodlight_light_off") != 1 {
		t.Error("the light was not switched off")
	}
	// toggle follows the current state (off → on).
	if err := run("222/light", "toggle"); err != nil {
		t.Fatal(err)
	}
	if e.f.requests("PUT /clients_api/doorbots/222/floodlight_light_on") != 2 {
		t.Error("toggle")
	}
	if err := run("222/siren", "turn_on"); err != nil {
		t.Fatal(err)
	}
	if e.f.requests("PUT /clients_api/doorbots/222/siren_on") != 1 {
		t.Error("siren on")
	}
	if err := run("222/siren", "turn_off"); err != nil {
		t.Fatal(err)
	}
	if e.f.requests("PUT /clients_api/doorbots/222/siren_off") != 1 {
		t.Error("siren off")
	}
	if err := run("333/play", "press"); err != nil {
		t.Fatal(err)
	}
	if e.f.requests("POST /clients_api/chimes/333/play_sound") != 1 {
		t.Error("chime")
	}
	// Every command refreshes the state right after.
	if n := e.f.requests("GET /clients_api/ring_devices"); n < 7 {
		t.Errorf("only %d device reads", n)
	}
	// Errors.
	for _, tc := range []struct{ cap, cmd, code string }{
		{"222/light", "dance", "unsupported_command"},
		{"333/play", "turn_on", "unsupported_command"},
		{"111/light", "turn_on", "unknown_capability"}, // a doorbell without a light
		{"999/light", "turn_on", "unknown_capability"},
		{"garbage", "turn_on", "unknown_capability"},
		{"111/online", "turn_on", "unknown_capability"}, // no such capability (sensors have no key in commands) -> falls through
	} {
		err := run(tc.cap, tc.cmd)
		if code := errCode(err); code != tc.code && !(tc.cap == "111/online" && code == "unsupported_command") {
			t.Errorf("%s %s: %v", tc.cap, tc.cmd, err)
		}
	}
}

func TestCommandErrorsFromRing(t *testing.T) {
	e := started(t)
	e.f.revoke()
	if code := errCode(e.h.Command(e.ctx, "222/light", "turn_on", nil)); code != "auth_failed" {
		t.Errorf("revoked: %s", code)
	}
}

func TestSnapshot(t *testing.T) {
	e := started(t)
	img, ct, err := e.h.Snapshot(e.ctx, "111/camera")
	if err != nil || ct != "image/jpeg" || len(img) != len(jpegBytes) {
		t.Fatalf("%d %s %v", len(img), ct, err)
	}
	if e.f.requests("PUT /clients_api/snapshots/update_all") != 1 {
		t.Error("the snapshot was not refreshed")
	}
	e.f.snapStatus = 404
	if _, _, err := e.h.Snapshot(e.ctx, "111/camera"); errCode(err) != "snapshot_unavailable" {
		t.Errorf("404: %v", err)
	}
	e.f.snapStatus = 0
	e.f.snapshot = []byte("<html>not a picture</html>")
	if _, _, err := e.h.Snapshot(e.ctx, "111/camera"); errCode(err) != "snapshot_unavailable" {
		t.Errorf("not a JPEG: %v", err)
	}
	if _, _, err := e.h.Snapshot(e.ctx, "111/light"); errCode(err) != "unknown_capability" {
		t.Errorf("not a camera: %v", err)
	}
	if _, _, err := e.h.Snapshot(e.ctx, "999/camera"); errCode(err) != "unknown_capability" {
		t.Errorf("unknown camera: %v", err)
	}
}

func TestUnreachableCloudLogsOncePerStateChange(t *testing.T) {
	e := started(t)
	r := e.runner(t)
	e.f.mu.Lock()
	e.f.apiStatus = 503
	e.f.mu.Unlock()
	for i := 0; i < 5; i++ {
		r.round(e.ctx)
	}
	st := e.out.state("111/online")
	if st.avail != pluginsdk.Unavailable || st.reason == "" || st.reported != nil {
		t.Errorf("state: %+v", st)
	}
	if st := e.out.state("222/light"); st.avail != pluginsdk.Unavailable {
		t.Errorf("light: %+v", st)
	}
	warns := 0
	for _, l := range e.out.logLines() {
		if strings.HasPrefix(l, "warn") {
			warns++
		}
	}
	if warns != 1 {
		t.Errorf("%d warnings: %v", warns, e.out.logLines())
	}
	// Recovery: values are back, one info line.
	e.f.mu.Lock()
	e.f.apiStatus = 0
	e.f.mu.Unlock()
	r.round(e.ctx)
	if st := e.out.state("111/online"); st.avail != pluginsdk.Available {
		t.Errorf("after recovery: %+v", st)
	}
	// A new outage warns again (a state change).
	e.f.mu.Lock()
	e.f.apiStatus = 503
	e.f.mu.Unlock()
	r.round(e.ctx)
	warns = 0
	for _, l := range e.out.logLines() {
		if strings.HasPrefix(l, "warn") {
			warns++
		}
	}
	if warns != 2 {
		t.Errorf("%d warnings after a second outage", warns)
	}
}

func TestRevokedSignInIsReportedAsAuthProblem(t *testing.T) {
	e := started(t)
	r := e.runner(t)
	e.f.revoke()
	r.round(e.ctx)
	st := e.out.state("111/battery")
	if st.avail != pluginsdk.Unavailable || st.reason != text("de", "reason_auth") {
		t.Errorf("state: %+v", st)
	}
	list, _ := e.act(t, "list", nil)
	if list["accounts"].([]any)[0].(map[string]any)["state"] != "auth" {
		t.Errorf("list: %v", list)
	}
	if _, err := e.act(t, "account_devices", map[string]string{"account": r.id}); errCode(err) != "auth_failed" {
		t.Errorf("account_devices: %v", err)
	}
}

func TestDeviceGoneFromAccount(t *testing.T) {
	e := started(t)
	e.f.mu.Lock()
	e.f.devices["chimes"] = []any{}
	e.f.mu.Unlock()
	e.runner(t).round(e.ctx)
	st := e.out.state("333/play")
	if st.avail != pluginsdk.Unavailable || st.reason != text("de", "reason_gone") {
		t.Errorf("state: %+v", st)
	}
	if st := e.out.state("111/online"); st.avail != pluginsdk.Available {
		t.Errorf("the others are affected: %+v", st)
	}
}

func TestRefreshTokenRotationIsPersisted(t *testing.T) {
	e := newEnv(t)
	e.signInAndAdd(t)
	before := f(e)
	e.f.expireAccess() // the access token dies; the plugin has to refresh
	// The runner refreshes with the stored token and the new one reaches the file.
	e.runner(t).round(e.ctx)
	list, err := e.h.store.load()
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	if list[0].Refresh == before || list[0].Refresh != f(e) {
		t.Errorf("stored token %q, current %q, before %q", list[0].Refresh, f(e), before)
	}
	// A restart continues with the stored token.
	e.restart(t)
	e.runner(t).round(e.ctx)
	if e.out.state("111/online").avail != pluginsdk.Available {
		t.Error("after a restart the account does not work")
	}
}

func TestSecretsNeverReachLogsOrStates(t *testing.T) {
	e := newEnv(t)
	e.signInAndAdd(t)
	r := e.runner(t)
	r.round(e.ctx)
	e.f.expireAccess()
	r.round(e.ctx)
	e.f.mu.Lock()
	e.f.apiStatus = 500
	e.f.mu.Unlock()
	r.round(e.ctx)
	e.f.revoke()
	r.round(e.ctx)
	_, _ = e.act(t, "login", map[string]string{"email": testEmail, "password": "wrong-" + testPassword})
	var all []string
	all = append(all, e.out.logLines()...)
	for id, st := range e.out.states {
		b, _ := json.Marshal(st)
		all = append(all, id+string(b))
	}
	for _, d := range e.out.devices {
		b, _ := json.Marshal(d)
		all = append(all, string(b))
	}
	joined := strings.Join(all, "\n")
	for _, sec := range []string{testPassword, "access-", "refresh-", "Bearer"} {
		if strings.Contains(joined, sec) {
			t.Errorf("%q appears in logs, states or devices", sec)
		}
	}
	// Also not in any action result or error.
	for _, a := range []string{"list", "status"} {
		raw, err := e.h.Action(context.Background(), a, nil)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "refresh-") || strings.Contains(string(raw), testPassword) {
			t.Errorf("%s result has a secret", a)
		}
	}
}

func TestConfigChangedRestartsRunnersWithNewIntervals(t *testing.T) {
	e := started(t)
	first := e.runner(t)
	if err := e.h.ConfigChanged(e.ctx, json.RawMessage(`{"poll_seconds":300,"event_seconds":10}`)); err != nil {
		t.Fatal(err)
	}
	second := e.runner(t)
	if second == first || second.pollEvery.Seconds() != 300 || second.eventEvery.Seconds() != 10 {
		t.Errorf("runner %v %v", second.pollEvery, second.eventEvery)
	}
	_ = e.h.ConfigChanged(e.ctx, json.RawMessage(`{"poll_seconds":1}`)) // invalid: defaults, warning
	if e.runner(t).pollEvery.Seconds() != defaultPollSeconds {
		t.Error("invalid configuration not replaced by defaults")
	}
}

func TestRunStopsOnContextCancel(t *testing.T) {
	e := started(t)
	r := e.runner(t)
	r.pollEvery, r.eventEvery = 20*1e6, 20*1e6
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.run(ctx); close(done) }()
	r.poke()
	cancel()
	<-done
}
