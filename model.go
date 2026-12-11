package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// Device classes. Ring lists doorbells and cameras in different groups of
// the ring_devices answer; the group decides what a device can do.
const (
	classDoorbell = "doorbell"
	classCamera   = "camera"
	classChime    = "chime"
	classIntercom = "intercom" // retrofit unit for apartment intercoms
)

// groups of the ring_devices answer the plugin understands. Alarm base
// stations ("base_stations") are not supported.
var groups = []struct{ name, class string }{
	{"doorbots", classDoorbell},
	{"authorized_doorbots", classDoorbell}, // doorbells shared with the account
	{"stickup_cams", classCamera},
	{"chimes", classChime},
	{"other", classIntercom}, // mixed group: only intercom_handset_* kinds are taken
}

// isIntercomKind reports whether a Ring kind of the "other" group is an
// intercom handset (audio or video).
func isIntercomKind(kind string) bool {
	return kind == "intercom_handset_audio" || kind == "intercom_handset_video"
}

// ringDevice is one device of the account as far as the plugin uses it.
type ringDevice struct {
	ID       int64
	Name     string
	Kind     string
	Class    string
	Serial   string
	Firmware string
	Online   *bool    // nil: Ring does not say
	Battery  *float64 // percent; nil for wired devices
	Light    *bool    // floodlight/spotlight: nil if the device has none
	Siren    *bool    // siren: nil if the device has none
	WiFi     *float64 // dBm, from the health endpoint
	// Subscribed says whether the account already gets ding events of the
	// device (intercom only; nil: Ring does not say).
	Subscribed *bool

	// Intercom settings: nil when Ring does not report the field (no
	// capability is created then).
	DoorbellVolume *int     // settings.doorbell_volume, 0-8
	MicVolume      *int     // settings.mic_volume, 0-11
	VoiceVolume    *int     // settings.voice_volume, 0-11
	UnlockSeconds  *float64 // settings.intercom_settings.config (JSON string) -> analog.unlock_duration
	ShowRecordings *bool    // features.show_recordings: the Ring subscription
	WiFiCategory   *string  // health endpoint: latest_signal_category
}

// Ranges of the intercom volumes (Ring apps / python-ring-doorbell, ring-client-api).
const (
	maxDoorbellVolume = 8
	maxMicVolume      = 11
	maxVoiceVolume    = 11
)

// rawDevice is the JSON of one entry of ring_devices.
type rawDevice struct {
	ID         json.Number     `json:"id"`
	Name       string          `json:"description"`
	Kind       string          `json:"kind"`
	DeviceID   string          `json:"device_id"`
	Firmware   string          `json:"firmware_version"`
	Subscribed *bool           `json:"subscribed"`
	Battery    json.RawMessage `json:"battery_life"`
	LedStatus  json.RawMessage `json:"led_status"`
	SirenStat  json.RawMessage `json:"siren_status"`
	Alerts     struct {
		Connection string `json:"connection"`
	} `json:"alerts"`
	// Kept raw: an odd "settings" or "features" must not hide the device.
	Settings json.RawMessage `json:"settings"`
	Features json.RawMessage `json:"features"`
}

// intOf reads a whole number in [0, max]; ok is false for anything else.
func intOf(raw json.RawMessage, max int) (int, bool) {
	f, ok := numberOf(raw)
	if !ok || f != math.Trunc(f) || f < 0 || f > float64(max) {
		return 0, false
	}
	return int(f), true
}

// unlockSeconds reads analog.unlock_duration from intercom_settings.config,
// which Ring sends as a JSON string (an object is accepted as well). Anything
// else, a broken string included, yields ok = false.
func unlockSeconds(config json.RawMessage) (float64, bool) {
	config = bytes.TrimSpace(config)
	if len(config) == 0 {
		return 0, false
	}
	if config[0] == '"' {
		var str string
		if json.Unmarshal(config, &str) != nil {
			return 0, false
		}
		config = []byte(str)
	}
	var c struct {
		Analog struct {
			Unlock json.RawMessage `json:"unlock_duration"`
		} `json:"analog"`
	}
	if json.Unmarshal(config, &c) != nil {
		return 0, false
	}
	f, ok := numberOf(c.Analog.Unlock)
	if !ok || f < 0 || f > 3600 {
		return 0, false
	}
	return f, true
}

// readIntercomSettings fills the intercom fields of d from the raw entry.
func readIntercomSettings(d *ringDevice, r rawDevice) {
	var st struct {
		DoorbellVolume json.RawMessage `json:"doorbell_volume"`
		MicVolume      json.RawMessage `json:"mic_volume"`
		VoiceVolume    json.RawMessage `json:"voice_volume"`
		Intercom       struct {
			Config json.RawMessage `json:"config"`
		} `json:"intercom_settings"`
	}
	if json.Unmarshal(r.Settings, &st) == nil {
		if v, ok := intOf(st.DoorbellVolume, maxDoorbellVolume); ok {
			d.DoorbellVolume = &v
		}
		if v, ok := intOf(st.MicVolume, maxMicVolume); ok {
			d.MicVolume = &v
		}
		if v, ok := intOf(st.VoiceVolume, maxVoiceVolume); ok {
			d.VoiceVolume = &v
		}
		if v, ok := unlockSeconds(st.Intercom.Config); ok {
			d.UnlockSeconds = &v
		}
	}
	var ft struct {
		ShowRecordings *bool `json:"show_recordings"`
	}
	if json.Unmarshal(r.Features, &ft) == nil {
		d.ShowRecordings = ft.ShowRecordings
	}
}

// numberOf reads a JSON number or a numeric string; ok is false for null,
// empty and anything else.
func numberOf(raw json.RawMessage) (float64, bool) {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" || s == "null" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func cleanText(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	t := strings.TrimSpace(b.String())
	if r := []rune(t); len(r) > max {
		t = string(r[:max])
	}
	return t
}

// parseDevices reads the ring_devices answer. Devices are sorted by name,
// then ID.
func parseDevices(body map[string]json.RawMessage) []ringDevice {
	var out []ringDevice
	seen := map[int64]bool{}
	for _, g := range groups {
		class := g.class
		raw, ok := body[g.name]
		if !ok {
			continue
		}
		var entries []json.RawMessage
		if json.Unmarshal(raw, &entries) != nil {
			continue
		}
		for _, entry := range entries {
			var r rawDevice
			if json.Unmarshal(entry, &r) != nil {
				continue // one odd entry must not hide the others
			}
			id, err := r.ID.Int64()
			if err != nil || id <= 0 || seen[id] {
				continue
			}
			if class == classIntercom && !isIntercomKind(r.Kind) {
				continue // other devices of the group (ONVIF cameras, garage openers …)
			}
			seen[id] = true
			d := ringDevice{ID: id, Name: cleanText(r.Name, 64), Kind: cleanText(r.Kind, 40), Class: class,
				Serial: cleanText(r.DeviceID, 40), Firmware: cleanText(r.Firmware, 40)}
			if class == classIntercom {
				d.Subscribed = r.Subscribed
				readIntercomSettings(&d, r)
			}
			if d.Name == "" {
				d.Name = "Ring " + strconv.FormatInt(id, 10)
			}
			switch strings.ToLower(r.Alerts.Connection) {
			case "online":
				v := true
				d.Online = &v
			case "offline":
				v := false
				d.Online = &v
			}
			if f, ok := numberOf(r.Battery); ok && f >= 0 && f <= 100 {
				d.Battery = &f
			}
			if s := strings.Trim(strings.TrimSpace(string(r.LedStatus)), `"`); s == "on" || s == "off" {
				v := s == "on"
				d.Light = &v
			}
			if len(r.SirenStat) > 0 && string(r.SirenStat) != "null" {
				var ss struct {
					Seconds float64 `json:"seconds_remaining"`
				}
				_ = json.Unmarshal(r.SirenStat, &ss)
				v := ss.Seconds > 0
				d.Siren = &v
			}
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if c := strings.Compare(strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)); c != 0 {
			return c < 0
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Capability keys.
const (
	keyOnline   = "online"
	keyBattery  = "battery"
	keyWiFi     = "wifi"
	keyDing     = "ding"
	keyMotion   = "motion"
	keyCamera   = "camera"
	keyLight    = "light"
	keySiren    = "siren"
	keyPlay     = "play"
	keyUnlock   = "unlock"
	keyLastDing = "last_ding"
	keyFirmware = "firmware"

	keyDoorbellVolume = "doorbell_volume"
	keyMicVolume      = "mic_volume"
	keyVoiceVolume    = "voice_volume"
	keyUnlockDuration = "unlock_duration"
	keyWiFiCategory   = "wifi_category"
	keySubscription   = "subscription"
)

// wifiCategories are the signal categories Ring is known to report; others
// are shown raw.
var wifiCategories = []string{"good", "fair", "poor"}

func deviceExtID(id int64) string { return "ring-" + strconv.FormatInt(id, 10) }

func capExtID(id int64, key string) string { return strconv.FormatInt(id, 10) + "/" + key }

// parseCapID splits a capability ID back into device ID and key.
func parseCapID(ext string) (int64, string, bool) {
	i := strings.IndexByte(ext, '/')
	if i <= 0 {
		return 0, "", false
	}
	id, err := strconv.ParseInt(ext[:i], 10, 64)
	return id, ext[i+1:], err == nil && id > 0
}

var modelNames = map[string]string{
	"doorbell": "Video Doorbell", "doorbell_v3": "Video Doorbell 2", "doorbell_v4": "Video Doorbell 2", "doorbell_v5": "Video Doorbell 2",
	"doorbell_portal": "Video Doorbell Pro", "doorbell_scallop": "Video Doorbell 3", "doorbell_scallop_lite": "Video Doorbell 3",
	"lpd_v1": "Video Doorbell Pro", "lpd_v2": "Video Doorbell Pro", "lpd_v4": "Video Doorbell Pro 2",
	"jbox_v1": "Video Doorbell Elite", "hp_cam_v1": "Floodlight Cam", "hp_cam_v2": "Spotlight Cam",
	"stickup_cam": "Stick Up Cam", "stickup_cam_v3": "Stick Up Cam", "stickup_cam_elite": "Stick Up Cam", "stickup_cam_mini": "Indoor Cam",
	"intercom_handset_audio": "Intercom", "intercom_handset_video": "Intercom Video",
	"chime": "Chime", "chime_pro": "Chime Pro", "chime_pro_v2": "Chime Pro",
}

// modelOf is a readable model name for a Ring kind; unknown kinds are shown
// as Ring reports them.
func modelOf(d ringDevice) string {
	if m, ok := modelNames[d.Kind]; ok {
		return m
	}
	return d.Kind
}

// buildDevice maps a Ring device to a HomeSphere device. The capability set
// follows what the device reports (battery, light, siren).
func buildDevice(d ringDevice, locale string) pluginsdk.Device {
	t := func(k string) string { return text(locale, k) }
	dev := pluginsdk.Device{ExternalID: deviceExtID(d.ID), Name: d.Name, Manufacturer: "Ring", Model: modelOf(d)}
	if d.Serial != "" {
		dev.Identifiers = append(dev.Identifiers, pluginsdk.Identifier{Kind: "serial", Value: d.Serial})
	}
	// Every capability belongs to a group (the boxes of the device page); the
	// group texts follow the system language.
	add := func(key, name, typ, hint string, diag bool, group string, attrs map[string]any) {
		a := map[string]any{"group": t(group)}
		for k, v := range attrs {
			a[k] = v
		}
		dev.Capabilities = append(dev.Capabilities, pluginsdk.Capability{ExternalID: capExtID(d.ID, key), Key: key, Name: name, Type: typ,
			DisplayHint: hint, Diagnostic: diag, Attributes: a})
	}
	rare := map[string]any{"report_on_change": true}
	number := func(max int) map[string]any {
		return map[string]any{"min": 0, "max": max, "step": 1, "report_on_change": true}
	}
	add(keyOnline, t("online"), pluginsdk.TypeBinarySensor, "connectivity", false, "group_status", nil)
	if d.Battery != nil {
		a := map[string]any{"unit": "%", "state_class": "measurement"}
		if d.Class == classDoorbell || d.Class == classIntercom {
			a["featured"] = true
		}
		add(keyBattery, t("battery"), pluginsdk.TypeSensor, "battery", false, "group_status", a)
	}
	add(keyWiFi, t("wifi"), pluginsdk.TypeSensor, "", true, "group_diag", map[string]any{"unit": "dBm", "state_class": "measurement"})
	switch d.Class {
	case classDoorbell:
		add(keyDing, t("ding"), pluginsdk.TypeEvent, "", false, "group_events", map[string]any{"events": []string{pluginsdk.EventPress}})
		fallthrough
	case classCamera:
		add(keyMotion, t("motion"), pluginsdk.TypeEvent, "", false, "group_events", map[string]any{"events": []string{eventMotion}})
		add(keyCamera, t("camera"), pluginsdk.TypeCamera, "", false, "group_camera", nil)
		if d.Light != nil {
			add(keyLight, t("light"), pluginsdk.TypeSwitch, "light", false, "group_actions", nil)
		}
		if d.Siren != nil {
			add(keySiren, t("siren"), pluginsdk.TypeSwitch, "", false, "group_actions", nil)
		}
	case classChime:
		add(keyPlay, t("play"), pluginsdk.TypeButton, "", false, "group_actions", nil)
	case classIntercom:
		// A momentary door release has no state to show (a lock would need
		// locked/unlocked and an auto-relock the plugin cannot know), so it is
		// a button, which the core offers with a confirmation-friendly name.
		// security_relevant: the core asks for a confirmation before every
		// press, as for locks (cores before v0.8.5 ignore the attribute).
		add(keyUnlock, t("unlock"), pluginsdk.TypeButton, "", false, "group_actions", map[string]any{"security_relevant": true})
		add(keyDing, t("ding_intercom"), pluginsdk.TypeEvent, "", false, "group_events", map[string]any{"events": []string{pluginsdk.EventPress}})
		add(keyLastDing, t("last_ding"), pluginsdk.TypeSensor, "timestamp", false, "group_status", map[string]any{"featured": true})
		if d.Firmware != "" {
			add(keyFirmware, t("firmware"), pluginsdk.TypeSensor, "", true, "group_diag", nil)
		}
		// Only what Ring reports: a missing field means no capability.
		volume := func(key string, v *int, max int) {
			if v != nil {
				dev.Capabilities = append(dev.Capabilities, pluginsdk.Capability{ExternalID: capExtID(d.ID, key), Key: key, Name: t(key),
					Type: pluginsdk.TypeNumber, ConfirmsState: true, Attributes: withGroup(number(max), t("group_settings"))})
			}
		}
		volume(keyDoorbellVolume, d.DoorbellVolume, maxDoorbellVolume)
		volume(keyMicVolume, d.MicVolume, maxMicVolume)
		volume(keyVoiceVolume, d.VoiceVolume, maxVoiceVolume)
		if d.UnlockSeconds != nil {
			add(keyUnlockDuration, t("unlock_duration"), pluginsdk.TypeSensor, "", false, "group_status",
				map[string]any{"unit": "s", "report_on_change": true})
		}
		if d.WiFiCategory != nil {
			labels := map[string]any{}
			for _, c := range wifiCategories {
				labels[c] = t("wifi_" + c)
			}
			add(keyWiFiCategory, t("wifi_category"), pluginsdk.TypeSensor, "", true, "group_diag",
				map[string]any{"value_labels": labels, "report_on_change": true})
		}
		if d.ShowRecordings != nil {
			add(keySubscription, t("subscription"), pluginsdk.TypeBinarySensor, "", true, "group_diag", rare)
		}
	}
	return dev
}

// withGroup returns attrs with the group set.
func withGroup(attrs map[string]any, group string) map[string]any {
	attrs["group"] = group
	return attrs
}

// eventMotion is the vendor event name of a motion detection.
const eventMotion = "motion"

// capSignature changes whenever the capability set of a device changes (so
// the device must be reported again).
func capSignature(dev pluginsdk.Device) string {
	var keys []string
	for _, c := range dev.Capabilities {
		keys = append(keys, c.Key)
	}
	return fmt.Sprintf("%s|%s|%s|%s", dev.Name, dev.Model, strings.Join(keys, ","), dev.Identifiers)
}
