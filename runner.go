package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const (
	healthEvery  = 5 * time.Minute
	failureEvery = 5 * time.Minute // retry interval while the sign-in is revoked
	maxSeenDings = 256
)

// sink is what the plugin reports to (the SDK client).
type sink interface {
	UpsertDevice(d pluginsdk.Device) error
	RemoveDevice(extID string) error
	StateWithReason(extCapID string, avail pluginsdk.Availability, reason string, reported any) error
	Logf(level, format string, args ...any)
}

// devState is what the runner knows about one device.
type devState struct {
	dev      ringDevice
	sig      string
	reported bool
	gone     bool
	wifi     *float64
	wifiCat  *string // signal category of the health endpoint (intercom)
	healthAt time.Time
	caps     []string // capability keys of the last report

	subscribed bool // the ding subscription was requested (intercom)
	histSeeded bool // the first history answer only marks existing events as seen (intercom)
}

// runner serves one Ring account: it polls the devices and the events and
// carries out commands. All fields below mu are guarded by it.
type runner struct {
	id, email string
	ses       *session
	out       sink
	locale    string

	pollEvery, eventEvery time.Duration
	settle, snapWait      time.Duration // pauses after a command / before reading a snapshot

	wake    chan struct{}
	roundMu sync.Mutex // one device round at a time

	mu       sync.Mutex
	ids      []int64
	names    map[int64]string
	devs     map[int64]*devState
	failure  string // "", "auth" or "cloud": what the last round reported
	seeded   bool   // the first dings answer only marks existing dings as seen
	seen     map[string]bool
	seenList []string
	seq      int64
	lastDing map[int64]time.Time // intercoms: time of the last ding
}

func newRunner(e accountEntry, ses *session, out sink, locale string, poll, events time.Duration) *runner {
	r := &runner{id: e.ID, email: e.Email, ses: ses, out: out, locale: locale, pollEvery: poll, eventEvery: events,
		settle: time.Second, snapWait: 2 * time.Second, wake: make(chan struct{}, 1),
		names: map[int64]string{}, devs: map[int64]*devState{}, seen: map[string]bool{}, lastDing: map[int64]time.Time{}, seq: time.Now().UnixMilli()}
	r.setDevices(e.Devices)
	return r
}

func (r *runner) setDevices(list []deviceRef) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = r.ids[:0]
	for _, d := range list {
		r.ids = append(r.ids, d.ID)
		r.names[d.ID] = d.Name
	}
}

func (r *runner) selected() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.ids...)
}

// poke asks the loop for an immediate round.
func (r *runner) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// run polls until ctx ends: devices every pollEvery, events every
// eventEvery.
func (r *runner) run(ctx context.Context) {
	r.round(ctx)
	r.eventRound(ctx)
	poll := time.NewTicker(r.pollEvery)
	ev := time.NewTicker(r.eventEvery)
	defer poll.Stop()
	defer ev.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			r.round(ctx)
		case <-ev.C:
			r.eventRound(ctx)
		case <-r.wake:
			r.round(ctx)
			r.eventRound(ctx)
		}
	}
}

func (r *runner) fetchDevices(ctx context.Context) ([]ringDevice, error) {
	var body map[string]json.RawMessage
	if err := r.ses.call(ctx, "GET", "/ring_devices", nil, &body); err != nil {
		return nil, err
	}
	return parseDevices(body), nil
}

func failureKind(err error) string {
	if errors.Is(err, errRevoked) {
		return "auth"
	}
	return "cloud"
}

// fail reports every known capability unavailable and logs once per change.
func (r *runner) fail(err error) {
	kind := failureKind(err)
	r.mu.Lock()
	changed := r.failure != kind
	r.failure = kind
	all := map[int64][]string{}
	for id, ds := range r.devs {
		all[id] = append([]string(nil), ds.caps...)
	}
	r.mu.Unlock()
	if !changed {
		return
	}
	reason := text(r.locale, "reason_cloud")
	if kind == "auth" {
		reason = text(r.locale, "reason_auth")
		r.out.Logf("warn", "Ring account %s: the sign-in is no longer valid, connect the account again", r.id)
	} else {
		r.out.Logf("warn", "Ring account %s: Ring is not reachable (%v)", r.id, err)
	}
	for id, keys := range all {
		for _, k := range keys {
			_ = r.out.StateWithReason(capExtID(id, k), pluginsdk.Unavailable, reason, nil)
		}
	}
}

func (r *runner) healthPath(d ringDevice) string {
	if d.Class == classChime {
		return "/chimes/" + strconv.FormatInt(d.ID, 10) + "/health"
	}
	return "/doorbots/" + strconv.FormatInt(d.ID, 10) + "/health"
}

// stringOf returns a JSON string value; any other type yields "".
func stringOf(raw json.RawMessage) string {
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	return v
}

// health reads the Wi-Fi signal and category. Ring's field names are not
// certain: python-ring-doorbell and ring-client-api use latest_signal_*, the
// plugin used wifi_signal_strength before, so both are read (latest first).
// Fields are read type-tolerant: an odd one must not spoil the others.
// Errors keep the last value.
func (r *runner) health(ctx context.Context, ds *devState) {
	var h struct {
		Health struct {
			LatestStrength json.RawMessage `json:"latest_signal_strength"`
			WiFiStrength   json.RawMessage `json:"wifi_signal_strength"`
			LatestCategory json.RawMessage `json:"latest_signal_category"`
			WiFiCategory   json.RawMessage `json:"wifi_signal_category"`
		} `json:"device_health"`
	}
	r.mu.Lock()
	ds.healthAt = time.Now()
	path := r.healthPath(ds.dev)
	r.mu.Unlock()
	if err := r.ses.call(ctx, "GET", path, nil, &h); err == nil {
		r.mu.Lock()
		for _, raw := range []json.RawMessage{h.Health.LatestStrength, h.Health.WiFiStrength} {
			if v, ok := numberOf(raw); ok {
				ds.wifi = &v
				break
			}
		}
		for _, raw := range []json.RawMessage{h.Health.LatestCategory, h.Health.WiFiCategory} {
			if c := strings.ToLower(cleanText(stringOf(raw), 20)); c != "" {
				ds.wifiCat = &c
				break
			}
		}
		r.mu.Unlock()
	}
}

// round reads the devices and reports them.
func (r *runner) round(ctx context.Context) {
	r.roundMu.Lock()
	defer r.roundMu.Unlock()
	list, err := r.fetchDevices(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.fail(err)
		}
		return
	}
	r.mu.Lock()
	if r.failure != "" {
		r.out.Logf("info", "Ring account %s is reachable again", r.id)
		r.failure = ""
	}
	r.mu.Unlock()

	byID := map[int64]ringDevice{}
	for _, d := range list {
		byID[d.ID] = d
	}
	for _, id := range r.selected() {
		d, ok := byID[id]
		r.mu.Lock()
		ds := r.devs[id]
		r.mu.Unlock()
		if !ok {
			if ds != nil && !ds.gone {
				r.mu.Lock()
				ds.gone = true
				caps := append([]string(nil), ds.caps...)
				r.mu.Unlock()
				for _, k := range caps {
					_ = r.out.StateWithReason(capExtID(id, k), pluginsdk.Unavailable, text(r.locale, "reason_gone"), nil)
				}
			}
			continue
		}
		if ds == nil {
			ds = &devState{dev: d}
			r.mu.Lock()
			r.devs[id] = ds
			r.mu.Unlock()
		}
		if ds.healthAt.IsZero() || time.Since(ds.healthAt) >= healthEvery {
			r.health(ctx, ds)
		}
		r.mu.Lock()
		ds.gone = false
		d.WiFi = ds.wifi
		d.WiFiCategory = ds.wifiCat
		ds.dev = d
		r.mu.Unlock()
		dev := buildDevice(d, r.locale)
		if sig := capSignature(dev); !ds.reported || sig != ds.sig {
			if err := r.out.UpsertDevice(dev); err != nil {
				r.out.Logf("warn", "Ring device %d cannot be reported: %v", id, err)
				continue
			}
			keys := make([]string, 0, len(dev.Capabilities))
			for _, c := range dev.Capabilities {
				keys = append(keys, c.Key)
			}
			r.mu.Lock()
			ds.sig, ds.reported, ds.caps = sig, true, keys
			r.mu.Unlock()
		}
		r.subscribe(ctx, d)
		r.report(d)
	}
}

// subscribe asks Ring once to send the ding events of an intercom to this
// account, as the official apps do for devices that are not subscribed yet.
// Errors are ignored: the history poll still finds the dings.
func (r *runner) subscribe(ctx context.Context, d ringDevice) {
	if d.Class != classIntercom || d.Subscribed == nil || *d.Subscribed {
		return
	}
	r.mu.Lock()
	ds := r.devs[d.ID]
	if ds == nil || ds.subscribed {
		r.mu.Unlock()
		return
	}
	ds.subscribed = true
	r.mu.Unlock()
	_ = r.ses.call(ctx, "POST", "/doorbots/"+idStr(d.ID)+"/subscribe", nil, nil)
}

func (r *runner) state(d ringDevice, key string, v map[string]any) {
	_ = r.out.StateWithReason(capExtID(d.ID, key), pluginsdk.Available, "", v)
}

// report sends the state of every capability except the events (they are
// reported when they happen).
func (r *runner) report(d ringDevice) {
	id := capExtID(d.ID, keyOnline)
	if d.Online != nil {
		r.state(d, keyOnline, map[string]any{"on": *d.Online})
	} else {
		_ = r.out.StateWithReason(id, pluginsdk.Unknown, "", nil)
	}
	if d.Battery != nil {
		r.state(d, keyBattery, map[string]any{"value": *d.Battery})
	}
	if d.WiFi != nil {
		r.state(d, keyWiFi, map[string]any{"value": *d.WiFi})
	}
	if d.Class == classIntercom {
		if d.Firmware != "" {
			r.state(d, keyFirmware, map[string]any{"value": d.Firmware})
		}
		for key, v := range map[string]*int{keyDoorbellVolume: d.DoorbellVolume, keyMicVolume: d.MicVolume, keyVoiceVolume: d.VoiceVolume} {
			if v != nil {
				r.state(d, key, map[string]any{"value": *v})
			}
		}
		if d.UnlockSeconds != nil {
			r.state(d, keyUnlockDuration, map[string]any{"value": *d.UnlockSeconds})
		}
		if d.WiFiCategory != nil {
			r.state(d, keyWiFiCategory, map[string]any{"value": *d.WiFiCategory})
		}
		if d.ShowRecordings != nil {
			r.state(d, keySubscription, map[string]any{"on": *d.ShowRecordings})
		}
		r.mu.Lock()
		at := r.lastDing[d.ID]
		r.mu.Unlock()
		if at.IsZero() {
			_ = r.out.StateWithReason(capExtID(d.ID, keyLastDing), pluginsdk.Unknown, "", nil)
		} else {
			r.state(d, keyLastDing, map[string]any{"value": at.UTC().Format(time.RFC3339)})
		}
	}
	if d.Light != nil {
		r.state(d, keyLight, map[string]any{"on": *d.Light})
	}
	if d.Siren != nil {
		r.state(d, keySiren, map[string]any{"on": *d.Siren})
	}
	if d.Online != nil && !*d.Online { // an offline device cannot be controlled or looked at
		for _, k := range []string{keyLight, keySiren, keyCamera, keyPlay, keyUnlock} {
			if r.has(d.ID, k) {
				_ = r.out.StateWithReason(capExtID(d.ID, k), pluginsdk.Unavailable, text(r.locale, "reason_cloud"), nil)
			}
		}
	}
}

func (r *runner) has(id int64, key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	ds := r.devs[id]
	if ds == nil {
		return false
	}
	for _, k := range ds.caps {
		if k == key {
			return true
		}
	}
	return false
}

// active is one entry of dings/active.
type active struct {
	ID      json.Number `json:"id"`
	IDStr   string      `json:"id_str"`
	Kind    string      `json:"kind"`
	Doorbot struct {
		ID json.Number `json:"id"`
	} `json:"doorbot"`
	DoorbotID json.Number `json:"doorbot_id"`
}

func (a active) key() string {
	if a.IDStr != "" {
		return a.IDStr
	}
	return a.ID.String()
}

func (a active) device() (int64, bool) {
	for _, n := range []json.Number{a.DoorbotID, a.Doorbot.ID} {
		if id, err := n.Int64(); err == nil && id > 0 {
			return id, true
		}
	}
	return 0, false
}

// eventRound reads the currently active dings (motion, doorbell press) and
// reports the new ones as events. The first answer after start only marks
// the dings that are already running, so a restart does not replay them.
func (r *runner) eventRound(ctx context.Context) {
	var list []active
	if err := r.ses.call(ctx, "GET", "/dings/active", nil, &list); err != nil {
		return // the device round reports unreachability
	}
	r.mu.Lock()
	seeded := r.seeded
	r.seeded = true
	var fresh []active
	for _, a := range list {
		k := a.key()
		if k == "" || k == "0" || r.seen[k] {
			continue
		}
		r.seen[k] = true
		r.seenList = append(r.seenList, k)
		if seeded {
			fresh = append(fresh, a)
		}
	}
	for len(r.seenList) > maxSeenDings {
		delete(r.seen, r.seenList[0])
		r.seenList = r.seenList[1:]
	}
	r.mu.Unlock()
	for _, a := range fresh {
		id, ok := a.device()
		if !ok {
			continue
		}
		key, event := "", ""
		switch a.Kind {
		case "ding":
			key, event = keyDing, pluginsdk.EventPress
		case "motion":
			key, event = keyMotion, eventMotion
		default:
			continue // on_demand and others
		}
		if !r.has(id, key) {
			continue
		}
		r.fire(id, key, event, time.Now())
	}
	r.intercomRound(ctx)
}

// fire reports an event; a ding of an intercom also sets its last-ding time.
func (r *runner) fire(id int64, key, event string, at time.Time) {
	r.mu.Lock()
	r.seq++
	seq := r.seq
	r.mu.Unlock()
	_ = r.out.StateWithReason(capExtID(id, key), pluginsdk.Available, "", map[string]any{"event": event, "seq": seq})
	if key == keyDing && r.has(id, keyLastDing) {
		r.setLastDing(id, at)
	}
}

func (r *runner) setLastDing(id int64, at time.Time) {
	r.mu.Lock()
	if !at.After(r.lastDing[id]) {
		r.mu.Unlock()
		return
	}
	r.lastDing[id] = at
	r.mu.Unlock()
	_ = r.out.StateWithReason(capExtID(id, keyLastDing), pluginsdk.Available, "", map[string]any{"value": at.UTC().Format(time.RFC3339)})
}

// historyEntry is one event of a device's history.
type historyEntry struct {
	ID        json.Number `json:"id"`
	IDStr     string      `json:"id_str"`
	Kind      string      `json:"kind"`
	CreatedAt string      `json:"created_at"`
}

func (h historyEntry) key() string {
	if h.IDStr != "" {
		return h.IDStr
	}
	return h.ID.String()
}

// maxDingAge: a ding found in the history that is older is not reported as
// an event (it happened before the plugin could have seen it).
const maxDingAge = 10 * time.Minute

// intercomRound polls the event history of every intercom. Whether Ring puts
// intercom dings into dings/active is not known (the official clients get
// them by push, which the plugin does not implement), so the history is the
// reliable source. Entries share the seen set with dings/active, so one ding
// seen on both paths is reported once. The first answer per device only marks
// the existing entries and sets the last-ding time.
func (r *runner) intercomRound(ctx context.Context) {
	for _, id := range r.selected() {
		if !r.has(id, keyDing) || !r.has(id, keyUnlock) {
			continue
		}
		var list []historyEntry
		if err := r.ses.call(ctx, "GET", "/doorbots/"+idStr(id)+"/history?limit=10", nil, &list); err != nil {
			continue // the device round reports unreachability
		}
		r.mu.Lock()
		ds := r.devs[id]
		if ds == nil {
			r.mu.Unlock()
			continue
		}
		seeded := ds.histSeeded
		ds.histSeeded = true
		type found struct {
			at time.Time
		}
		var fresh []found
		var newest time.Time
		for _, h := range list {
			if h.Kind != "ding" {
				continue
			}
			at, err := time.Parse(time.RFC3339, h.CreatedAt)
			if err != nil {
				at = time.Time{}
			}
			if at.After(newest) {
				newest = at
			}
			k := h.key()
			if k == "" || k == "0" || r.seen[k] {
				continue
			}
			r.seen[k] = true
			r.seenList = append(r.seenList, k)
			if seeded && (at.IsZero() || time.Since(at) <= maxDingAge) {
				fresh = append(fresh, found{at})
			}
		}
		for len(r.seenList) > maxSeenDings {
			delete(r.seen, r.seenList[0])
			r.seenList = r.seenList[1:]
		}
		r.mu.Unlock()
		if !seeded && !newest.IsZero() {
			r.setLastDing(id, newest)
		}
		for _, f := range fresh {
			at := f.at
			if at.IsZero() {
				at = time.Now()
			}
			r.fire(id, keyDing, pluginsdk.EventPress, at)
		}
	}
}

// removeDevice forgets a device and removes it from HomeSphere.
func (r *runner) removeDevice(id int64) {
	r.mu.Lock()
	delete(r.devs, id)
	delete(r.names, id)
	keep := r.ids[:0]
	for _, x := range r.ids {
		if x != id {
			keep = append(keep, x)
		}
	}
	r.ids = keep
	r.mu.Unlock()
	_ = r.out.RemoveDevice(deviceExtID(id))
}

// removeAll removes every device of the account from HomeSphere.
func (r *runner) removeAll() {
	for _, id := range r.selected() {
		r.removeDevice(id)
	}
}

func (r *runner) deviceOf(id int64) (ringDevice, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ds, ok := r.devs[id]
	if !ok {
		return ringDevice{}, false
	}
	return ds.dev, true
}

func idStr(id int64) string { return strconv.FormatInt(id, 10) }

// command carries out a command of a capability.
func (r *runner) command(ctx context.Context, id int64, key, name string, args map[string]any) error {
	d, ok := r.deviceOf(id)
	if !ok || !r.has(id, key) {
		return pluginsdk.Errorf("unknown_capability", "no such capability")
	}
	var err error
	written := -1 // the volume that was written (confirmed below)
	switch key {
	case keyDoorbellVolume, keyMicVolume, keyVoiceVolume:
		if name != "set_value" {
			return pluginsdk.Errorf("unsupported_command", "command %q is not supported", name)
		}
		n, err2 := volumeArg(key, args)
		if err2 != nil {
			return err2
		}
		written = n
		err = r.setVolume(ctx, d, key, n)
	case keyLight, keySiren:
		on, err2 := wantOn(name, currentOn(d, key))
		if err2 != nil {
			return err2
		}
		err = r.switchOn(ctx, d, key, on)
	case keyUnlock:
		if name != "press" {
			return pluginsdk.Errorf("unsupported_command", "command %q is not supported", name)
		}
		if d.Online != nil && !*d.Online {
			return pluginsdk.ErrUnavailable
		}
		err = r.ses.command(ctx, "PUT", "/devices/"+idStr(id)+"/device_rpc", unlockBody())
	case keyPlay:
		if name != "press" {
			return pluginsdk.Errorf("unsupported_command", "command %q is not supported", name)
		}
		err = r.ses.call(ctx, "POST", "/chimes/"+idStr(id)+"/play_sound", map[string]string{"kind": "ding"}, nil)
	default:
		return pluginsdk.Errorf("unsupported_command", "the capability takes no commands")
	}
	if err != nil {
		return commandError(err)
	}
	if written >= 0 {
		// The core waits for the written value. The re-read below shows
		// what Ring really holds: a value Ring ignored is corrected at once.
		r.state(d, key, map[string]any{"value": written})
	}
	if r.settle > 0 {
		select {
		case <-time.After(r.settle):
		case <-ctx.Done():
		}
	}
	r.round(ctx)
	return nil
}

// volumeMax is the upper limit of a volume capability.
func volumeMax(key string) int {
	switch key {
	case keyDoorbellVolume:
		return maxDoorbellVolume
	case keyMicVolume:
		return maxMicVolume
	}
	return maxVoiceVolume
}

// volumeArg reads the whole number "value" of set_value and checks the range
// of the capability.
func volumeArg(key string, args map[string]any) (int, error) {
	max := volumeMax(key)
	var f float64
	switch v := args["value"].(type) {
	case float64:
		f = v
	case int:
		f = float64(v)
	case int64:
		f = float64(v)
	case json.Number:
		var err error
		if f, err = v.Float64(); err != nil {
			return 0, pluginsdk.Errorf("invalid_args", "value must be a number")
		}
	default:
		return 0, pluginsdk.Errorf("invalid_args", "value must be a number")
	}
	if math.IsNaN(f) || f != math.Trunc(f) || f < 0 || f > float64(max) {
		return 0, pluginsdk.Errorf("invalid_args", "value must be a whole number from 0 to %d", max)
	}
	return int(f), nil
}

// setVolume writes a volume. The doorbell volume goes to the doorbot
// settings as a form parameter; microphone and voice volume are JSON
// patches of the device settings API.
func (r *runner) setVolume(ctx context.Context, d ringDevice, key string, n int) error {
	switch key {
	case keyDoorbellVolume:
		return r.ses.call(ctx, "PUT", "/doorbots/"+idStr(d.ID),
			url.Values{"doorbot[settings][doorbell_volume]": {strconv.Itoa(n)}}, nil)
	}
	return r.ses.deviceSettings(ctx, "PATCH", "/devices/"+idStr(d.ID)+"/settings",
		map[string]any{"volume_settings": map[string]int{key: n}})
}

func currentOn(d ringDevice, key string) bool {
	if key == keyLight {
		return d.Light != nil && *d.Light
	}
	return d.Siren != nil && *d.Siren
}

func wantOn(name string, current bool) (bool, error) {
	switch name {
	case "turn_on":
		return true, nil
	case "turn_off":
		return false, nil
	case "toggle":
		return !current, nil
	}
	return false, pluginsdk.Errorf("unsupported_command", "command %q is not supported", name)
}

func (r *runner) switchOn(ctx context.Context, d ringDevice, key string, on bool) error {
	base := "/doorbots/" + idStr(d.ID)
	switch {
	case key == keyLight && on:
		return r.ses.call(ctx, "PUT", base+"/floodlight_light_on", nil, nil)
	case key == keyLight:
		return r.ses.call(ctx, "PUT", base+"/floodlight_light_off", nil, nil)
	case on:
		return r.ses.call(ctx, "PUT", base+"/siren_on", map[string]int{"duration": 30}, nil)
	}
	return r.ses.call(ctx, "PUT", base+"/siren_off", nil, nil)
}

// commandError translates an API error to an error code of the core.
func commandError(err error) error {
	switch {
	case errors.Is(err, errRevoked):
		return pluginsdk.Errorf("auth_failed", "the Ring sign-in is no longer valid")
	case errors.Is(err, errRateLimited):
		return pluginsdk.Errorf("rate_limited", "Ring is rate limiting the requests")
	case errors.Is(err, errNotFound):
		return pluginsdk.ErrUnavailable
	}
	return pluginsdk.Errorf("cloud_error", "Ring did not accept the command: %v", err)
}

// snapshot asks the camera for a new picture and reads it.
func (r *runner) snapshot(ctx context.Context, id int64) ([]byte, string, error) {
	if !r.has(id, keyCamera) {
		return nil, "", pluginsdk.Errorf("unknown_capability", "no such camera")
	}
	_ = r.ses.call(ctx, "PUT", "/snapshots/update_all", map[string]any{"doorbot_ids": []int64{id}, "refresh": true}, nil)
	if r.snapWait > 0 {
		select {
		case <-time.After(r.snapWait):
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	data, _, err := r.ses.do(ctx, "GET", "/snapshots/image/"+idStr(id), nil, maxImageBody, "image/jpeg")
	if err != nil {
		if errors.Is(err, errNotFound) {
			return nil, "", pluginsdk.Errorf("snapshot_unavailable", "Ring has no picture for this camera")
		}
		return nil, "", commandError(err)
	}
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return nil, "", pluginsdk.Errorf("snapshot_unavailable", "Ring did not return a picture")
	}
	return data, "image/jpeg", nil
}

// unlockBody is the JSON-RPC request that opens the door (ring-client-api's
// RingIntercom.unlock): door 0, user 0.
func unlockBody() map[string]any {
	return map[string]any{
		"command_name": "device_rpc",
		"request": map[string]any{
			"jsonrpc": "2.0",
			"method":  "unlock_door",
			"params":  map[string]int{"door_id": 0, "user_id": 0},
		},
	}
}
