package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

func decodeDevices(t *testing.T, raw string) []ringDevice {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	return parseDevices(body)
}

func TestParseDevices(t *testing.T) {
	list := decodeDevices(t, `{
	  "doorbots": [{"id": 111, "description": "Haustür", "kind": "lpd_v4", "battery_life": "87", "alerts": {"connection": "online"}},
	               {"id": 112, "description": "  ", "kind": "doorbell", "battery_life": null}],
	  "authorized_doorbots": [{"id": 113, "description": "Geteilt", "kind": "doorbell_v4", "battery_life": 55.5, "alerts": {"connection": "offline"}}],
	  "stickup_cams": [{"id": 222, "description": "Garage", "kind": "hp_cam_v1", "led_status": "on", "siren_status": {"seconds_remaining": 12}},
	                   {"id": 111, "description": "duplicate"}],
	  "chimes": [{"id": 333, "description": "Flur", "kind": "chime_pro"}],
	  "base_stations": [{"id": 444, "description": "Alarm"}],
	  "other": 7
	}`)
	var names []string
	for _, d := range list {
		names = append(names, d.Name)
	}
	if got := strings.Join(names, "|"); got != "Flur|Garage|Geteilt|Haustür|Ring 112" {
		t.Fatalf("devices (sorted by name, base station skipped, duplicate dropped): %s", got)
	}
	byID := map[int64]ringDevice{}
	for _, d := range list {
		byID[d.ID] = d
	}
	if d := byID[111]; d.Battery == nil || *d.Battery != 87 || d.Online == nil || !*d.Online || d.Class != classDoorbell {
		t.Errorf("111: %+v", d)
	}
	if d := byID[112]; d.Battery != nil || d.Online != nil {
		t.Errorf("112 (null battery, no connection info): %+v", d)
	}
	if d := byID[113]; d.Battery == nil || *d.Battery != 55.5 || d.Online == nil || *d.Online {
		t.Errorf("113: %+v", d)
	}
	if d := byID[222]; d.Light == nil || !*d.Light || d.Siren == nil || !*d.Siren || d.Class != classCamera {
		t.Errorf("222: %+v", d)
	}
	if d := byID[333]; d.Class != classChime || d.Light != nil || d.Siren != nil {
		t.Errorf("333: %+v", d)
	}
}

func TestParseDevicesRejectsBadValues(t *testing.T) {
	list := decodeDevices(t, `{"doorbots": [{"id": 0, "description": "zero"}, {"id": -3}, {"id": "x"},
	  {"id": 5, "description": "ok", "battery_life": "150"}, {"id": 6, "description": "ok2", "battery_life": "abc", "led_status": "weird"}]}`)
	if len(list) != 2 {
		t.Fatalf("%d devices", len(list))
	}
	for _, d := range list {
		if d.Battery != nil || d.Light != nil {
			t.Errorf("invalid values accepted: %+v", d)
		}
	}
}

func TestCleanText(t *testing.T) {
	if got := cleanText("  a\x00b\nc  ", 10); got != "abc" {
		t.Errorf("%q", got)
	}
	if got := cleanText(strings.Repeat("ä", 100), 5); got != "äääää" {
		t.Errorf("%q", got)
	}
}

func capKeys(d pluginsdk.Device) map[string]pluginsdk.Capability {
	m := map[string]pluginsdk.Capability{}
	for _, c := range d.Capabilities {
		m[c.Key] = c
	}
	return m
}

// displayCompat of the core (internal/devices/captypes.go) for the hints used here.
var allowedHints = map[string][]string{
	"connectivity": {pluginsdk.TypeBinarySensor},
	"battery":      {pluginsdk.TypeSensor},
	"light":        {pluginsdk.TypeLight, pluginsdk.TypeSwitch},
}

func TestBuildDevice(t *testing.T) {
	yes, no := true, false
	bat := 80.0
	tests := []struct {
		name string
		dev  ringDevice
		want []string
		not  []string
	}{
		{"doorbell with battery", ringDevice{ID: 1, Name: "D", Kind: "lpd_v4", Class: classDoorbell, Battery: &bat, Online: &yes},
			[]string{"online", "battery", "wifi", "ding", "motion", "camera"}, []string{"light", "siren", "play"}},
		{"wired doorbell", ringDevice{ID: 2, Name: "D", Class: classDoorbell},
			[]string{"online", "wifi", "ding", "motion", "camera"}, []string{"battery"}},
		{"floodlight cam", ringDevice{ID: 3, Name: "C", Kind: "hp_cam_v1", Class: classCamera, Light: &no, Siren: &no},
			[]string{"online", "wifi", "motion", "camera", "light", "siren"}, []string{"ding", "play"}},
		{"chime", ringDevice{ID: 4, Name: "G", Kind: "chime_pro", Class: classChime},
			[]string{"online", "wifi", "play"}, []string{"ding", "motion", "camera", "light"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := buildDevice(tc.dev, "de")
			caps := capKeys(d)
			for _, k := range tc.want {
				if _, ok := caps[k]; !ok {
					t.Errorf("no %s capability", k)
				}
			}
			for _, k := range tc.not {
				if _, ok := caps[k]; ok {
					t.Errorf("unexpected %s capability", k)
				}
			}
			for _, c := range d.Capabilities {
				if c.Name == "" || !strings.HasPrefix(c.ExternalID, deviceExtID(tc.dev.ID)[len("ring-"):]+"/") {
					t.Errorf("capability %+v", c)
				}
				if c.DisplayHint != "" {
					ok := false
					for _, typ := range allowedHints[c.DisplayHint] {
						ok = ok || typ == c.Type
					}
					if !ok {
						t.Errorf("display hint %q is not valid for type %s", c.DisplayHint, c.Type)
					}
				}
			}
			if d.Manufacturer != "Ring" || d.ExternalID != deviceExtID(tc.dev.ID) {
				t.Errorf("device %+v", d)
			}
		})
	}
	d := buildDevice(ringDevice{ID: 3, Class: classCamera, Name: "C", Light: &no, Siren: &no}, "de")
	if c := capKeys(d)[keyWiFi]; !c.Diagnostic {
		t.Error("the Wi-Fi signal is diagnostic data")
	}
	if c := capKeys(d)[keyMotion]; c.Type != pluginsdk.TypeEvent {
		t.Errorf("motion is %s", c.Type)
	}
}

func TestCapIDRoundTrip(t *testing.T) {
	id, key, ok := parseCapID(capExtID(987654321, "light"))
	if !ok || id != 987654321 || key != "light" {
		t.Errorf("%d %s %v", id, key, ok)
	}
	for _, bad := range []string{"", "x", "/light", "abc/light", "-5/light", "0/x"} {
		if _, _, ok := parseCapID(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestNamesInBothLanguages(t *testing.T) {
	for k := range textDE {
		if textDE[k] == "" || textEN[k] == "" {
			t.Errorf("name %s missing in a language", k)
		}
	}
	if len(textDE) != len(textEN) {
		t.Error("de and en have different keys")
	}
	for _, k := range []string{"online", "battery", "wifi", "ding", "motion", "camera", "light", "siren", "play"} {
		if text("de", k) == text("en", k) && k != "online" && k != "camera" {
			t.Errorf("%s is not translated", k)
		}
	}
	for in, want := range map[string]string{"de": "de", "EN": "en", "en-US": "en", "de_DE": "de", "fr": "de", "": "de"} {
		if got := normalizeLocale(in); got != want {
			t.Errorf("normalizeLocale(%q) = %s", in, got)
		}
	}
	if text("en", "light") != "Light" || text("de", "light") != "Licht" || text("xx", "light") != "Licht" {
		t.Error("locale selection")
	}
}
