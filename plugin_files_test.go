package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

type schemaFile struct {
	Required   []string `json:"required"`
	Properties map[string]struct {
		Type    string   `json:"type"`
		Format  string   `json:"format"`
		Title   string   `json:"title"`
		Min     *float64 `json:"minimum"`
		Max     *float64 `json:"maximum"`
		Default *float64 `json:"default"`
	} `json:"properties"`
}

func TestSchemaMatchesTheCode(t *testing.T) {
	var s schemaFile
	readJSON(t, "plugin/schema.json", &s)
	if len(s.Required) != 0 {
		t.Errorf("required %v: everything is optional", s.Required)
	}
	for name, p := range s.Properties {
		if p.Format == "password" {
			t.Errorf("%s is a password: the config holds no secrets", name)
		}
	}
	want := map[string][3]int{"poll_seconds": {minPollSeconds, maxPollSeconds, defaultPollSeconds},
		"event_seconds": {minEventSeconds, maxEventSeconds, defaultEventSeconds}}
	for name, w := range want {
		p, ok := s.Properties[name]
		if !ok || p.Type != "integer" || p.Min == nil || p.Max == nil || p.Default == nil ||
			int(*p.Min) != w[0] || int(*p.Max) != w[1] || int(*p.Default) != w[2] {
			t.Errorf("%s: %+v", name, p)
		}
	}
	if len(s.Properties) != len(want) {
		t.Errorf("properties %v", s.Properties)
	}
}

func TestEveryTitleIsTranslated(t *testing.T) {
	var s schemaFile
	readJSON(t, "plugin/schema.json", &s)
	var de, en map[string]string
	readJSON(t, "plugin/i18n/de.json", &de)
	readJSON(t, "plugin/i18n/en.json", &en)
	if len(de) != len(en) {
		t.Errorf("de has %d texts, en %d", len(de), len(en))
	}
	for k := range de {
		if en[k] == "" {
			t.Errorf("no en text for %s", k)
		}
	}
	for k := range en {
		if de[k] == "" {
			t.Errorf("no de text for %s", k)
		}
	}
	for lang, tr := range map[string]map[string]string{"de": de, "en": en} {
		for name, p := range s.Properties {
			if tr[p.Title] == "" {
				t.Errorf("%s: no text for %s (%s)", lang, p.Title, name)
			}
		}
		for k := range tr {
			if strings.HasPrefix(k, "ring.ui.") || strings.HasPrefix(k, "ring.add.") || strings.HasPrefix(k, "ring.err.") {
				continue // texts of the UI page
			}
			found := false
			for _, p := range s.Properties {
				found = found || p.Title == k
			}
			if !found {
				t.Errorf("%s: translation %s belongs to no property", lang, k)
			}
		}
	}
}

func TestManifest(t *testing.T) {
	b, err := os.ReadFile("plugin/plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := string(b)
	for _, want := range []string{"id: ring\n", "name: {de: Ring, en: Ring}", "version: 0.3.0\n", "protocol: 1\n", "executable: plugin-ring",
		"config_schema: schema.json", "translations: i18n", "element: ring-page", "element: ring-add-page", "script: ui/ring-page.js",
		"add_device:", "page: add", "inoffiziell", "unofficial"} {
		if !strings.Contains(m, want) {
			t.Errorf("plugin.yaml lacks %q", want)
		}
	}
	// The actions the code serves are exactly those declared, all admin only.
	for _, a := range []string{"status", "list", "refresh", "login", "login_code", "account_devices", "add", "remove", "remove_account"} {
		if !strings.Contains(m, "id: "+a+", min: admin") {
			t.Errorf("action %s is not declared admin-only", a)
		}
	}
	if strings.Contains(m, "min: control") || strings.Contains(m, "min: view") {
		t.Error("an action is open to non-admins")
	}
	src, _ := os.ReadFile("actions.go")
	for _, c := range regexp.MustCompile(`case "([a-z_]+)":`).FindAllStringSubmatch(string(src), -1) {
		if !strings.Contains(m, "id: "+c[1]+", min: admin") {
			t.Errorf("the code serves action %s but plugin.yaml does not declare it", c[1])
		}
	}
	if m := regexp.MustCompile(`min: ([a-z]+)`).FindAllStringSubmatch(m, -1); len(m) == 0 {
		t.Error("no min levels")
	}
}

// Every text key the page uses exists in both languages, and every error code
// the actions return has a text.
func TestPageTextsAndErrorCodesAreTranslated(t *testing.T) {
	js, err := os.ReadFile("plugin/ui/ring-page.js")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`tr\('(ring\.[a-z_.]+)'`).FindAllStringSubmatch(string(js), -1) {
		keys[m[1]] = true
	}
	for _, m := range regexp.MustCompile("tr\\(`(ring\\.[a-z_.]+)\\$\\{").FindAllStringSubmatch(string(js), -1) {
		var suffixes []string
		switch m[1] {
		case "ring.ui.state.":
			suffixes = []string{"ok", "starting", "auth", "cloud"}
		case "ring.add.class.":
			suffixes = []string{"doorbell", "camera", "chime", "intercom"}
		default:
			t.Errorf("dynamic key %s has no known suffixes", m[1])
		}
		for _, s := range suffixes {
			keys[m[1]+s] = true
		}
	}
	goSrc := ""
	for _, f := range []string{"actions.go"} {
		b, _ := os.ReadFile(f)
		goSrc += string(b)
	}
	for _, m := range regexp.MustCompile(`pluginsdk\.Errorf\("([a-z_]+)"`).FindAllStringSubmatch(goSrc, -1) {
		if m[1] != "plugin_error" && m[1] != "unknown_action" {
			keys["ring.err."+m[1]] = true
		}
	}
	if len(keys) < 40 {
		t.Fatalf("only %d keys found: the extraction broke", len(keys))
	}
	for _, lang := range []string{"de", "en"} {
		var tr map[string]string
		readJSON(t, "plugin/i18n/"+lang+".json", &tr)
		for k := range keys {
			if tr[k] == "" {
				t.Errorf("%s: no text for %s", lang, k)
			}
		}
		// The unofficial notice and the warning about the password are on the pages.
		for _, k := range []string{"ring.ui.unofficial", "ring.add.hint"} {
			if tr[k] == "" {
				t.Errorf("%s: no %s", lang, k)
			}
		}
	}
	// The error codes the page can get from the API errors of apiError.
	for _, c := range []string{"login_failed", "code_invalid", "code_required", "auth_failed", "rate_limited", "cloud_error"} {
		var de map[string]string
		readJSON(t, "plugin/i18n/de.json", &de)
		if de["ring.err."+c] == "" {
			t.Errorf("no text for error %s", c)
		}
	}
}

// The page runs in a sandboxed iframe: no form submit, no fetch of its own
// for actions; texts come from window.smarthome.t first.
func TestPageWorksInTheSandbox(t *testing.T) {
	b, err := os.ReadFile("plugin/ui/ring-page.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, bad := range []string{"'submit'", "\"submit\"", "<form", "el('form'", "type: 'submit'", "window.top", "window.parent", "localStorage"} {
		if strings.Contains(js, bad) {
			t.Errorf("the page relies on something the sandbox forbids (%s)", bad)
		}
	}
	if strings.Count(js, "fetch(") != 1 || !strings.Contains(js, "config-schema") || !strings.Contains(js, "window.origin !== 'null'") && !strings.Contains(js, "viaCore('ring.ui.refresh') !== undefined") {
		t.Error("the only fetch must be the translation fallback")
	}
	if strings.Index(js, "viaCore(key)") > strings.Index(js, "texts[key]") {
		t.Error("window.smarthome.t must come before the fallback texts")
	}
	if !strings.Contains(js, "window.smarthome.pluginAction") || !strings.Contains(js, "'Enter'") {
		t.Error("actions via pluginAction and Enter handling expected")
	}
	// Every action the page calls is declared.
	manifest, _ := os.ReadFile("plugin/plugin.yaml")
	for _, m := range regexp.MustCompile(`call\('([a-z_]+)'`).FindAllStringSubmatch(js, -1) {
		if !strings.Contains(string(manifest), "id: "+m[1]+",") {
			t.Errorf("the page calls undeclared action %s", m[1])
		}
	}
	// The password is dropped from the page after the request.
	if !strings.Contains(js, "this.form.password = ''") {
		t.Error("the page keeps the password")
	}
	// DOM is built without innerHTML.
	if strings.Contains(js, "innerHTML") {
		t.Error("innerHTML used")
	}
}
