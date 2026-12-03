package main

import "strings"

// defaultLocale is used when the core sends no or an unknown language.
const defaultLocale = "de"

// normalizeLocale reduces the system language sent by the core ("de", "en",
// perhaps "de-DE") to a supported one; anything else becomes "de".
func normalizeLocale(locale string) string {
	l := strings.ToLower(strings.TrimSpace(locale))
	if i := strings.IndexAny(l, "-_"); i > 0 {
		l = l[:i]
	}
	if l == "de" || l == "en" {
		return l
	}
	return defaultLocale
}

var textDE = map[string]string{
	"online": "Online", "battery": "Batterie", "wifi": "WLAN-Signal", "ding": "Klingeln", "motion": "Bewegung",
	"camera": "Kamera", "light": "Licht", "siren": "Sirene", "play": "Klingelton abspielen",
	"unlock": "Tür öffnen", "ding_intercom": "Es hat geklingelt", "last_ding": "Letztes Klingeln", "firmware": "Firmware",
	"reason_auth": "Ring-Anmeldung abgelaufen: Konto neu verbinden", "reason_cloud": "Ring nicht erreichbar",
	"reason_gone": "Nicht mehr im Ring-Konto",
}

var textEN = map[string]string{
	"online": "Online", "battery": "Battery", "wifi": "Wi-Fi signal", "ding": "Doorbell press", "motion": "Motion",
	"camera": "Camera", "light": "Light", "siren": "Siren", "play": "Play chime",
	"unlock": "Open door", "ding_intercom": "Someone rang", "last_ding": "Last ring", "firmware": "Firmware",
	"reason_auth": "Ring sign-in expired: reconnect the account", "reason_cloud": "Ring is unreachable",
	"reason_gone": "No longer in the Ring account",
}

// text returns the name with the given key in the locale (normalized here).
func text(locale, key string) string {
	if normalizeLocale(locale) == "en" {
		return textEN[key]
	}
	return textDE[key]
}
