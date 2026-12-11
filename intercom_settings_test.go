package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// intercomEntry is the ring_devices entry of the fake intercom (555).
func intercomEntry(t *testing.T, e *env) map[string]any {
	t.Helper()
	return e.f.devices["other"].([]any)[0].(map[string]any)
}

const fullConfig = `{"analog":{"unlock_duration":5,"other":1},"digital":{}}`

// startedFull starts with an intercom that reports every setting.
func startedFull(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	in := intercomEntry(t, e)
	in["settings"] = map[string]any{"doorbell_volume": 3, "mic_volume": 7, "voice_volume": 11,
		"intercom_settings": map[string]any{"config": fullConfig}}
	in["features"] = map[string]any{"show_recordings": true}
	e.f.wifiCat = map[int64]string{555: "good"}
	e.signInAndAdd(t)
	e.runner(t).round(e.ctx)
	return e
}

var settingKeys = []string{keyDoorbellVolume, keyMicVolume, keyVoiceVolume, keyUnlockDuration, keyWiFiCategory, keySubscription}

func TestIntercomSettingsCapabilities(t *testing.T) {
	e := startedFull(t)
	dev, ok := e.out.deviceByID("ring-555")
	if !ok {
		t.Fatal("no intercom")
	}
	caps := capKeys(dev)
	for _, k := range settingKeys {
		if _, ok := caps[k]; !ok {
			t.Fatalf("capability %s missing", k)
		}
	}
	for k, max := range map[string]int{keyDoorbellVolume: 8, keyMicVolume: 11, keyVoiceVolume: 11} {
		c := caps[k]
		if c.Type != pluginsdk.TypeNumber || !c.ConfirmsState || c.Diagnostic {
			t.Errorf("%s: %+v", k, c)
		}
		if c.Attributes["min"] != 0 || c.Attributes["max"] != max || c.Attributes["step"] != 1 {
			t.Errorf("%s attributes: %v", k, c.Attributes)
		}
		if c.Attributes["group"] != "Einstellungen" {
			t.Errorf("%s group %v", k, c.Attributes["group"])
		}
	}
	if c := caps[keyUnlockDuration]; c.Type != pluginsdk.TypeSensor || c.Attributes["unit"] != "s" || c.Attributes["report_on_change"] != true {
		t.Errorf("unlock_duration: %+v", c)
	}
	c := caps[keyWiFiCategory]
	labels, _ := c.Attributes["value_labels"].(map[string]any)
	if c.Type != pluginsdk.TypeSensor || !c.Diagnostic || labels["good"] != "gut" || labels["fair"] != "mittel" || labels["poor"] != "schlecht" ||
		c.Attributes["report_on_change"] != true || c.Attributes["group"] != "Diagnose" {
		t.Errorf("wifi_category: %+v", c)
	}
	if c := caps[keySubscription]; c.Type != pluginsdk.TypeBinarySensor || !c.Diagnostic {
		t.Errorf("subscription: %+v", c)
	}
	if caps[keyDoorbellVolume].Name != "Klingel-Lautstärke" || caps[keyUnlockDuration].Name != "Öffnungsdauer" || caps[keySubscription].Name != "Ring-Abo" {
		t.Error("german names")
	}
	// English names, labels and groups.
	en := buildDevice(ringDevice{ID: 5, Class: classIntercom, DoorbellVolume: new(int), WiFiCategory: new(string)}, "en")
	for _, c := range en.Capabilities {
		switch c.Key {
		case keyDoorbellVolume:
			if c.Name != "Doorbell volume" || c.Attributes["group"] != "Settings" {
				t.Errorf("en %+v", c)
			}
		case keyWiFiCategory:
			if c.Name != "Wi-Fi quality" || c.Attributes["value_labels"].(map[string]any)["poor"] != "poor" {
				t.Errorf("en %+v", c)
			}
		}
	}
	for id, want := range map[string]map[string]any{
		"555/doorbell_volume": {"value": 3.0}, "555/mic_volume": {"value": 7.0}, "555/voice_volume": {"value": 11.0},
		"555/unlock_duration": {"value": 5.0}, "555/wifi_category": {"value": "good"}, "555/subscription": {"on": true},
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
}

func TestIntercomWithoutSettingsHasNoSettingCapabilities(t *testing.T) {
	e := started(t) // the standard fake intercom reports none of the fields
	dev, _ := e.out.deviceByID("ring-555")
	for _, k := range settingKeys {
		if _, ok := capKeys(dev)[k]; ok {
			t.Errorf("capability %s without a field", k)
		}
	}
	// A single field creates a single capability.
	d := ringDevice{ID: 5, Class: classIntercom, MicVolume: new(int)}
	got := capKeys(buildDevice(d, "de"))
	for _, k := range settingKeys {
		if _, ok := got[k]; ok != (k == keyMicVolume) {
			t.Errorf("%s: %v", k, ok)
		}
	}
	// Doorbells and cameras never get the intercom settings.
	for _, class := range []string{classDoorbell, classCamera, classChime} {
		dev := buildDevice(ringDevice{ID: 6, Class: class, DoorbellVolume: new(int), ShowRecordings: new(bool)}, "de")
		for _, k := range settingKeys {
			if _, ok := capKeys(dev)[k]; ok {
				t.Errorf("%s has %s", class, k)
			}
		}
	}
}

func TestParseIntercomSettings(t *testing.T) {
	parse := func(entry string) ringDevice {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(`{"other":[`+entry+`]}`), &body); err != nil {
			t.Fatal(err)
		}
		l := parseDevices(body)
		if len(l) != 1 {
			t.Fatalf("%s: %d devices", entry, len(l))
		}
		return l[0]
	}
	d := parse(`{"id":5,"kind":"intercom_handset_audio","settings":{"doorbell_volume":"4","mic_volume":0,"voice_volume":11,
	  "intercom_settings":{"config":"{\"analog\":{\"unlock_duration\":7.5}}"}},"features":{"show_recordings":false}}`)
	if d.DoorbellVolume == nil || *d.DoorbellVolume != 4 || d.MicVolume == nil || *d.MicVolume != 0 || d.VoiceVolume == nil || *d.VoiceVolume != 11 ||
		d.UnlockSeconds == nil || *d.UnlockSeconds != 7.5 || d.ShowRecordings == nil || *d.ShowRecordings {
		t.Errorf("%+v", d)
	}
	// Invalid values: no capability, the device stays.
	for _, entry := range []string{
		`{"id":5,"kind":"intercom_handset_audio","settings":{"doorbell_volume":9,"mic_volume":12,"voice_volume":-1}}`,
		`{"id":5,"kind":"intercom_handset_audio","settings":{"doorbell_volume":1.5,"mic_volume":"x","voice_volume":null}}`,
		`{"id":5,"kind":"intercom_handset_audio","settings":"oops","features":[1]}`,
		`{"id":5,"kind":"intercom_handset_audio","settings":null,"features":null}`,
	} {
		d := parse(entry)
		if d.DoorbellVolume != nil || d.MicVolume != nil || d.VoiceVolume != nil || d.ShowRecordings != nil {
			t.Errorf("%s: %+v", entry, d)
		}
	}
}

func TestUnlockDurationParsing(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		want         float64
		ok           bool
	}{
		{"string", `"{\"analog\":{\"unlock_duration\":5}}"`, 5, true},
		{"object", `{"analog":{"unlock_duration":3}}`, 3, true},
		{"zero", `"{\"analog\":{\"unlock_duration\":0}}"`, 0, true},
		{"broken string", `"{\"analog\":{\"unlock_dur"`, 0, false},
		{"not json inside", `"hello"`, 0, false},
		{"empty string", `""`, 0, false},
		{"null", `null`, 0, false},
		{"missing", `"{\"analog\":{}}"`, 0, false},
		{"no analog", `"{}"`, 0, false},
		{"negative", `"{\"analog\":{\"unlock_duration\":-1}}"`, 0, false},
		{"text", `"{\"analog\":{\"unlock_duration\":\"soon\"}}"`, 0, false},
		{"number", `12`, 0, false},
		{"array", `[1]`, 0, false},
	} {
		got, ok := unlockSeconds(json.RawMessage(tc.config))
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: %v %v", tc.name, got, ok)
		}
	}
	// A broken config yields no capability and does not drop the device.
	e := newEnv(t)
	intercomEntry(t, e)["settings"] = map[string]any{"mic_volume": 4, "intercom_settings": map[string]any{"config": "{broken"}}
	e.signInAndAdd(t)
	e.runner(t).round(e.ctx)
	dev, ok := e.out.deviceByID("ring-555")
	if !ok {
		t.Fatal("device lost")
	}
	if _, ok := capKeys(dev)[keyUnlockDuration]; ok {
		t.Error("unlock_duration from a broken string")
	}
	if _, ok := capKeys(dev)[keyMicVolume]; !ok {
		t.Error("mic_volume lost")
	}
}

func TestIntercomVolumeWrites(t *testing.T) {
	e := startedFull(t)
	for _, tc := range []struct {
		cap                    string
		value                  any
		method, path, ct, body string
	}{
		{"555/doorbell_volume", 5.0, "PUT", "/clients_api/doorbots/555", "application/x-www-form-urlencoded", "doorbot%5Bsettings%5D%5Bdoorbell_volume%5D=5"},
		{"555/mic_volume", 9.0, "PATCH", "/devices/v1/devices/555/settings", "application/json", `{"volume_settings":{"mic_volume":9}}`},
		{"555/voice_volume", 0.0, "PATCH", "/devices/v1/devices/555/settings", "application/json", `{"volume_settings":{"voice_volume":0}}`},
	} {
		before := len(e.f.writes)
		if err := e.h.Command(e.ctx, tc.cap, "set_value", map[string]any{"value": tc.value}); err != nil {
			t.Fatalf("%s: %v", tc.cap, err)
		}
		if len(e.f.writes) != before+1 {
			t.Fatalf("%s: %d writes", tc.cap, len(e.f.writes)-before)
		}
		w := e.f.writes[before]
		if w.Method != tc.method || w.Path != tc.path || w.ContentType != tc.ct || w.Body != tc.body {
			t.Errorf("%s: %+v", tc.cap, w)
		}
	}
	// The form decodes to the Ring parameter.
	v, _ := url.ParseQuery(e.f.writes[0].Body)
	if v.Get("doorbot[settings][doorbell_volume]") != "5" {
		t.Errorf("form %v", v)
	}
	// The device is read again after a write.
	if n := e.f.requests("GET /clients_api/ring_devices"); n < 4 {
		t.Errorf("%d device reads", n)
	}
}

func TestIntercomVolumeRejectsInvalid(t *testing.T) {
	e := startedFull(t)
	for _, tc := range []struct {
		cap  string
		args map[string]any
	}{
		{"555/doorbell_volume", map[string]any{"value": 9.0}},
		{"555/doorbell_volume", map[string]any{"value": -1.0}},
		{"555/mic_volume", map[string]any{"value": 12.0}},
		{"555/voice_volume", map[string]any{"value": 12.0}},
		{"555/voice_volume", map[string]any{"value": 2.5}},
		{"555/mic_volume", map[string]any{"value": "5"}},
		{"555/mic_volume", map[string]any{"value": nil}},
		{"555/mic_volume", map[string]any{}},
		{"555/mic_volume", nil},
	} {
		err := e.h.Command(e.ctx, tc.cap, "set_value", tc.args)
		if errCode(err) != "invalid_args" {
			t.Errorf("%s %v: %v", tc.cap, tc.args, err)
		} else if pe, _ := err.(*pluginsdk.Error); pe.Message == "" {
			t.Errorf("%s: no message", tc.cap)
		}
	}
	if errCode(e.h.Command(e.ctx, "555/mic_volume", "turn_on", map[string]any{"value": 3.0})) != "unsupported_command" {
		t.Error("another command accepted")
	}
	if len(e.f.writes) != 0 {
		t.Errorf("rejected values were sent: %v", e.f.writes)
	}
	// Edges are accepted.
	if err := e.h.Command(e.ctx, "555/doorbell_volume", "set_value", map[string]any{"value": 8.0}); err != nil {
		t.Error(err)
	}
	// A device without the field has no such capability.
	e2 := started(t)
	if errCode(e2.h.Command(e2.ctx, "555/mic_volume", "set_value", map[string]any{"value": 3.0})) != "unknown_capability" {
		t.Error("write without the capability")
	}
}

func TestIntercomVolumeRingErrors(t *testing.T) {
	e := startedFull(t)
	for _, tc := range []struct {
		status int
		code   string
	}{{500, "cloud_error"}, {429, "rate_limited"}, {404, "unavailable"}} {
		e.f.writeStatus = tc.status
		for _, c := range []string{"555/doorbell_volume", "555/mic_volume"} {
			err := e.h.Command(e.ctx, c, "set_value", map[string]any{"value": 2.0})
			if tc.code == "unavailable" {
				if err != pluginsdk.ErrUnavailable {
					t.Errorf("%d %s: %v", tc.status, c, err)
				}
			} else if errCode(err) != tc.code {
				t.Errorf("%d %s: %v", tc.status, c, err)
			}
		}
	}
	if got := e.out.state("555/mic_volume").reported["value"]; got != 7.0 {
		t.Errorf("a failed write changed the state: %v", got)
	}
	e.f.writeStatus = http.StatusOK
}

func TestEveryCapabilityHasAGroup(t *testing.T) {
	yes := true
	one := 1
	f, s := 1.0, "good"
	devs := []ringDevice{
		{ID: 1, Class: classDoorbell, Battery: &f, Light: &yes, Siren: &yes, Firmware: "1"},
		{ID: 2, Class: classCamera, Light: &yes, Siren: &yes},
		{ID: 3, Class: classChime},
		{ID: 4, Class: classIntercom, Battery: &f, Firmware: "1", DoorbellVolume: &one, MicVolume: &one, VoiceVolume: &one,
			UnlockSeconds: &f, ShowRecordings: &yes, WiFiCategory: &s},
	}
	for _, loc := range []string{"de", "en"} {
		for _, d := range devs {
			for _, c := range buildDevice(d, loc).Capabilities {
				g, _ := c.Attributes["group"].(string)
				if g == "" || len([]rune(g)) > 40 {
					t.Errorf("%s %s %s: group %q", loc, d.Class, c.Key, g)
				}
				if feat, has := c.Attributes["featured"]; has && feat != true {
					t.Errorf("%s: featured %v", c.Key, feat)
				}
			}
		}
	}
	// Highlighted: last ring and battery of intercoms, battery of doorbells.
	featured := func(d ringDevice) map[string]bool {
		m := map[string]bool{}
		for _, c := range buildDevice(d, "de").Capabilities {
			if c.Attributes["featured"] == true {
				m[c.Key] = true
			}
		}
		return m
	}
	if m := featured(devs[3]); len(m) != 2 || !m[keyLastDing] || !m[keyBattery] {
		t.Errorf("intercom featured: %v", m)
	}
	if m := featured(devs[0]); len(m) != 1 || !m[keyBattery] {
		t.Errorf("doorbell featured: %v", m)
	}
	if m := featured(devs[1]); len(m) != 0 {
		t.Errorf("camera featured: %v", m)
	}
	// Existing keys stay as they are.
	if got := capKeys(buildDevice(devs[3], "de")); got[keyUnlock].Key == "" || got[keyLastDing].Key == "" || got[keyWiFi].Key == "" {
		t.Error("an existing key changed")
	}
}

func TestReportOnChangeOnlyOnPlainSensors(t *testing.T) {
	e := startedFull(t)
	dev, _ := e.out.deviceByID("ring-555")
	for k, c := range capKeys(dev) {
		_, has := c.Attributes["report_on_change"]
		if has != (c.Type == pluginsdk.TypeSensor && (k == keyUnlockDuration || k == keyWiFiCategory)) {
			t.Errorf("%s (%s): report_on_change %v", k, c.Type, has)
		}
	}
}

func TestVolumeWriteIsReadBackAndCorrected(t *testing.T) {
	e := startedFull(t)
	before := e.f.requests("GET /clients_api/ring_devices")
	if err := e.h.Command(e.ctx, "555/mic_volume", "set_value", map[string]any{"value": 2.0}); err != nil {
		t.Fatal(err)
	}
	if e.f.requests("GET /clients_api/ring_devices") != before+1 {
		t.Error("no re-read after the write")
	}
	// Ring ignored the write (the fake still says 7): the re-read has the last word.
	if got := e.out.state("555/mic_volume").reported["value"]; got != 7.0 {
		t.Errorf("state %v, want the value Ring holds", got)
	}
}

func TestHealthFieldVariants(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		dbm        float64
		hasDBm     bool
		cat        string
	}{
		{"latest", `{"device_health":{"latest_signal_strength":-50,"latest_signal_category":"Good"}}`, -50, true, "good"},
		{"wifi", `{"device_health":{"wifi_signal_strength":-70,"wifi_signal_category":"poor"}}`, -70, true, "poor"},
		{"both prefer latest", `{"device_health":{"latest_signal_strength":-50,"wifi_signal_strength":-70,"latest_signal_category":"fair","wifi_signal_category":"poor"}}`, -50, true, "fair"},
		{"category number", `{"device_health":{"latest_signal_strength":-55,"latest_signal_category":3}}`, -55, true, ""},
		{"category object", `{"device_health":{"wifi_signal_strength":-60,"latest_signal_category":{"a":1}}}`, -60, true, ""},
		{"object falls back to alt", `{"device_health":{"latest_signal_category":{"a":1},"wifi_signal_category":"good"}}`, 0, false, "good"},
	} {
		ds := &devState{dev: ringDevice{ID: 555, Class: classIntercom}}
		e := newEnv(t)
		e.f.healthBody = tc.body
		e.signInAndAdd(t)
		e.runner(t).health(e.ctx, ds)
		if tc.hasDBm != (ds.wifi != nil) || (ds.wifi != nil && *ds.wifi != tc.dbm) {
			t.Errorf("%s: dBm %v", tc.name, ds.wifi)
		}
		got := ""
		if ds.wifiCat != nil {
			got = *ds.wifiCat
		}
		if got != tc.cat {
			t.Errorf("%s: category %q", tc.name, got)
		}
	}
}
