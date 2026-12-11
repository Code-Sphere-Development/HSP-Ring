// Command plugin-ring brings Ring doorbells, cameras and chimes into
// HomeSphere through the unofficial Ring cloud API (the one the Ring apps
// use). It signs in with the Ring account once (password and 2FA code), keeps
// only the refresh token and polls the cloud. Ring offers no supported API
// for third parties: this can break whenever Ring changes its service.
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

type handler struct {
	mu      sync.Mutex
	out     sink
	ctx     context.Context
	locale  string
	cfg     config
	store   *store
	runners map[string]*runner
	cancels map[string]context.CancelFunc
	login   map[string]*loginSession
	dataDir string

	// Seams (zero values select the real ones).
	oauthURL, apiURL string
	httpc            *http.Client
	manual           bool // no polling loops: tests call round themselves
	settle, snapWait *time.Duration
}

func main() { pluginsdk.Run("ring", &handler{}) }

func (h *handler) Start(ctx context.Context, c *pluginsdk.Client, raw json.RawMessage) error {
	h.mu.Lock()
	h.locale = normalizeLocale(c.Locale())
	h.mu.Unlock()
	return h.start(ctx, c, raw)
}

// start returns at once: the first contact with Ring happens in the
// background, so the plugin is Ready even while Ring is unreachable.
func (h *handler) start(ctx context.Context, out sink, raw json.RawMessage) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.out, h.ctx = out, ctx
	if h.dataDir == "" {
		h.dataDir = os.Getenv(pluginsdk.EnvData)
	}
	if h.locale == "" {
		h.locale = defaultLocale
	}
	h.store = &store{dir: h.dataDir}
	h.runners = map[string]*runner{}
	h.cancels = map[string]context.CancelFunc{}
	h.login = map[string]*loginSession{}
	cfg, err := parseConfig(raw)
	if err != nil {
		out.Logf("warn", "Ring plugin configuration invalid, using the defaults: %v", err)
	}
	h.cfg = cfg
	accounts, err := h.store.load()
	if err != nil {
		out.Logf("warn", "Ring plugin: the saved accounts cannot be read: %v", err)
	}
	for _, e := range accounts {
		h.startRunnerLocked(e)
	}
	return nil
}

func (h *handler) newAPI(hardware string) *ringAPI {
	return newRingAPI(h.oauthURL, h.apiURL, hardware, h.httpc)
}

// startRunnerLocked (re)starts the runner of an account.
func (h *handler) startRunnerLocked(e accountEntry) *runner {
	if cancel := h.cancels[e.ID]; cancel != nil {
		cancel()
	}
	id := e.ID
	ses := resumeSession(h.newAPI(e.Hardware), e.Refresh, func(tok string) {
		if err := h.store.setRefresh(id, tok); err != nil {
			h.out.Logf("warn", "Ring account %s: the new sign-in token could not be saved: %v", id, err)
		}
	})
	r := newRunner(e, ses, h.out, h.locale, time.Duration(h.cfg.PollSeconds)*time.Second, time.Duration(h.cfg.EventSeconds)*time.Second)
	if h.settle != nil {
		r.settle = *h.settle
	}
	if h.snapWait != nil {
		r.snapWait = *h.snapWait
	}
	h.runners[e.ID] = r
	ctx, cancel := context.WithCancel(h.ctx)
	h.cancels[e.ID] = cancel
	if !h.manual {
		go r.run(ctx)
	}
	return r
}

func (h *handler) stopRunnerLocked(id string) {
	if cancel := h.cancels[id]; cancel != nil {
		cancel()
	}
	delete(h.cancels, id)
	delete(h.runners, id)
}

// runnerOf finds the runner serving a device.
func (h *handler) runnerOf(id int64) *runner {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := make([]string, 0, len(h.runners))
	for k := range h.runners {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	for _, k := range ids {
		for _, d := range h.runners[k].selected() {
			if d == id {
				return h.runners[k]
			}
		}
	}
	return nil
}

func (h *handler) Command(ctx context.Context, extCapID, name string, args map[string]any) error {
	id, key, ok := parseCapID(extCapID)
	if !ok {
		return pluginsdk.Errorf("unknown_capability", "no such capability")
	}
	r := h.runnerOf(id)
	if r == nil {
		return pluginsdk.Errorf("unknown_capability", "no such capability")
	}
	return r.command(ctx, id, key, name, args)
}

func (h *handler) Snapshot(ctx context.Context, extCapID string) ([]byte, string, error) {
	id, key, ok := parseCapID(extCapID)
	if !ok || key != keyCamera {
		return nil, "", pluginsdk.Errorf("unknown_capability", "no such camera")
	}
	r := h.runnerOf(id)
	if r == nil {
		return nil, "", pluginsdk.Errorf("unknown_capability", "no such camera")
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second) // the core waits 10 seconds
	defer cancel()
	return r.snapshot(ctx, id)
}

// ConfigChanged takes new intervals; the runners restart with them.
func (h *handler) ConfigChanged(ctx context.Context, raw json.RawMessage) error {
	cfg, err := parseConfig(raw)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		h.out.Logf("warn", "Ring plugin configuration invalid, using the defaults: %v", err)
	}
	h.cfg = cfg
	accounts, lerr := h.store.load()
	if lerr != nil {
		return nil
	}
	for _, e := range accounts {
		h.startRunnerLocked(e)
	}
	return nil
}

// cleanEmail trims and bounds an e-mail address.
func cleanEmail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 254 || strings.ContainsAny(s, " \t\r\n") || !strings.Contains(s, "@") {
		return ""
	}
	return s
}
