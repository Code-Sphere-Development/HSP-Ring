package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The unofficial Ring API as the Ring apps use it. Nothing here is a
// documented, supported interface of Ring: it can change without notice.
const (
	defaultOAuthURL = "https://oauth.ring.com"
	defaultAPIURL   = "https://api.ring.com"
	clientID        = "ring_official_android"
	userAgent       = "android:com.ringapp"
	apiVersion      = "11"

	requestTimeout = 20 * time.Second
	maxJSONBody    = 2 << 20 // bytes of a JSON answer
	maxImageBody   = 4 << 20 // bytes of a snapshot (pluginsdk.MaxSnapshotSize)
	tokenSlack     = 60 * time.Second
)

// Errors of the Ring API. None of them carries a password, token or a
// response body.
var (
	errLogin       = errors.New("account or password not accepted")
	errCodeInvalid = errors.New("verification code not accepted")
	errRevoked     = errors.New("the sign-in was revoked or expired")
	errRateLimited = errors.New("Ring is rate limiting the requests")
	errNotFound    = errors.New("not found")
)

// twoFactorError says Ring wants a verification code; State is sms, totp or
// another method name, Phone the (already masked) number of the SMS.
type twoFactorError struct{ State, Phone string }

func (e *twoFactorError) Error() string { return "a verification code is required" }

// statusError is any other HTTP failure; Status is the code.
type statusError struct{ Status int }

func (e *statusError) Error() string { return "Ring answered with HTTP " + strconv.Itoa(e.Status) }

var (
	stateRe = regexp.MustCompile(`^[a-z_]{1,16}$`)
	phoneRe = regexp.MustCompile(`^[0-9xX*+ -]{1,24}$`)
)

// tokenSet is the answer of the OAuth endpoint. It is never logged.
type tokenSet struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Expires int    `json:"expires_in"`
}

// ringAPI talks to the Ring OAuth and REST endpoints. Redirects are not
// followed: the bearer token must not travel to another host.
type ringAPI struct {
	http     *http.Client
	oauthURL string
	apiURL   string
	hardware string // hardware ID: Ring ties a refresh token to it
}

func newRingAPI(oauthURL, apiURL, hardware string, hc *http.Client) *ringAPI {
	if hc == nil {
		hc = &http.Client{Timeout: requestTimeout}
	}
	c := *hc
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if oauthURL == "" {
		oauthURL = defaultOAuthURL
	}
	if apiURL == "" {
		apiURL = defaultAPIURL
	}
	return &ringAPI{http: &c, oauthURL: strings.TrimRight(oauthURL, "/"), apiURL: strings.TrimRight(apiURL, "/"), hardware: hardware}
}

func (a *ringAPI) send(ctx context.Context, method, rawURL string, hdr map[string]string, body any, limit int64) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var rd io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case url.Values: // form parameters, as the settings endpoint of the doorbots expects
		rd = strings.NewReader(b.Encode())
		contentType = "application/x-www-form-urlencoded"
	default:
		enc, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rd = bytes.NewReader(enc)
		contentType = "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return nil, 0, errors.New("invalid request")
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("hardware_id", a.hardware)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		// url.Error would repeat the URL; the URL holds no secret, but keep errors terse.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, 0, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("reading the answer: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, resp.StatusCode, errors.New("the answer is too large")
	}
	return data, resp.StatusCode, nil
}

// grant posts to the OAuth endpoint. The code, if set, is the 2FA code.
func (a *ringAPI) grant(ctx context.Context, body map[string]string, code string) (tokenSet, error) {
	hdr := map[string]string{"2fa-support": "true", "X-API-LANG": "en"}
	if code != "" {
		hdr["2fa-code"] = code
	}
	body["client_id"], body["scope"] = clientID, "client"
	data, status, err := a.send(ctx, http.MethodPost, a.oauthURL+"/oauth/token", hdr, body, maxJSONBody)
	if err != nil {
		return tokenSet{}, err
	}
	var errBody struct {
		Error    string `json:"error"`
		TSVState string `json:"tsv_state"`
		Phone    string `json:"phone"`
	}
	_ = json.Unmarshal(data, &errBody)
	switch {
	case status == http.StatusOK:
		var ts tokenSet
		if json.Unmarshal(data, &ts) != nil || ts.Access == "" || ts.Refresh == "" {
			return tokenSet{}, errors.New("Ring answered without tokens")
		}
		if ts.Expires <= 0 {
			ts.Expires = 3600
		}
		return ts, nil
	case status == http.StatusPreconditionFailed:
		if code != "" {
			return tokenSet{}, errCodeInvalid
		}
		te := &twoFactorError{State: "unknown"}
		if stateRe.MatchString(errBody.TSVState) {
			te.State = errBody.TSVState
		}
		if phoneRe.MatchString(errBody.Phone) {
			te.Phone = errBody.Phone
		}
		return tokenSet{}, te
	case status == http.StatusTooManyRequests:
		return tokenSet{}, errRateLimited
	case status == http.StatusBadRequest && errBody.Error == "invalid_grant":
		if code != "" {
			return tokenSet{}, errCodeInvalid
		}
		return tokenSet{}, errLogin
	case status == http.StatusUnauthorized || status == http.StatusBadRequest:
		return tokenSet{}, errLogin
	}
	return tokenSet{}, &statusError{status}
}

// passwordGrant signs in with account and password (and a 2FA code in the
// second step). The password is not kept.
func (a *ringAPI) passwordGrant(ctx context.Context, email, password, code string) (tokenSet, error) {
	return a.grant(ctx, map[string]string{"grant_type": "password", "username": email, "password": password}, code)
}

// refreshGrant exchanges a refresh token; Ring answers with a new one.
func (a *ringAPI) refreshGrant(ctx context.Context, refresh string) (tokenSet, error) {
	ts, err := a.grant(ctx, map[string]string{"grant_type": "refresh_token", "refresh_token": refresh}, "")
	if errors.Is(err, errLogin) || errors.Is(err, errCodeInvalid) {
		return tokenSet{}, errRevoked
	}
	var te *twoFactorError
	if errors.As(err, &te) {
		return tokenSet{}, errRevoked
	}
	return ts, err
}

// session is a signed-in account: it keeps the access token fresh and calls
// onRefresh with every new refresh token (Ring rotates them), so the caller
// can store it.
type session struct {
	api       *ringAPI
	mu        sync.Mutex
	access    string
	expires   time.Time
	refresh   string
	onRefresh func(refresh string)
	now       func() time.Time
}

func newSession(api *ringAPI, ts tokenSet, onRefresh func(string)) *session {
	s := &session{api: api, onRefresh: onRefresh, now: time.Now}
	s.adopt(ts)
	return s
}

// resumeSession starts from a stored refresh token: the first request
// refreshes.
func resumeSession(api *ringAPI, refresh string, onRefresh func(string)) *session {
	return &session{api: api, refresh: refresh, onRefresh: onRefresh, now: time.Now}
}

func (s *session) adopt(ts tokenSet) {
	s.access, s.refresh = ts.Access, ts.Refresh
	s.expires = s.now().Add(time.Duration(ts.Expires) * time.Second)
}

func (s *session) refreshToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refresh
}

// bearer returns a valid access token, refreshing it when it is about to
// expire (or when force is set because the API refused it).
func (s *session) bearer(ctx context.Context, force bool, stale string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.access != "" && !force && s.now().Add(tokenSlack).Before(s.expires) {
		return s.access, nil
	}
	if force && s.access != stale && s.access != "" {
		return s.access, nil // someone else refreshed meanwhile
	}
	ts, err := s.api.refreshGrant(ctx, s.refresh)
	if err != nil {
		return "", err
	}
	changed := ts.Refresh != s.refresh
	s.adopt(ts)
	if changed && s.onRefresh != nil {
		s.onRefresh(ts.Refresh)
	}
	return s.access, nil
}

// call runs an API request (path below /clients_api) and decodes the JSON
// answer into out (if not nil). A 401 refreshes the token once.
func (s *session) call(ctx context.Context, method, path string, body, out any) error {
	data, _, err := s.do(ctx, method, path, body, maxJSONBody, "application/json")
	if err != nil {
		return err
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Ring answered with unexpected data")
		}
	}
	return nil
}

func (s *session) do(ctx context.Context, method, path string, body any, limit int64, accept string) ([]byte, int, error) {
	u := s.api.apiURL + "/clients_api" + path
	if strings.Contains(path, "?") {
		u += "&api_version=" + apiVersion
	} else {
		u += "?api_version=" + apiVersion
	}
	return s.doURL(ctx, method, u, body, limit, accept)
}

// command sends a JSON body to the commands API (path below /commands/v1),
// which the apps use for device RPCs such as opening the door of an
// intercom. The answer is not interpreted: only the status counts.
func (s *session) command(ctx context.Context, method, path string, body any) error {
	_, _, err := s.doURL(ctx, method, s.api.apiURL+"/commands/v1"+path, body, maxJSONBody, "application/json")
	return err
}

// deviceSettings sends a JSON body to the device settings API (path below
// /devices/v1), which the apps use for the microphone and voice volume of an
// intercom. The answer is not interpreted: only the status counts.
func (s *session) deviceSettings(ctx context.Context, method, path string, body any) error {
	_, _, err := s.doURL(ctx, method, s.api.apiURL+"/devices/v1"+path, body, maxJSONBody, "application/json")
	return err
}

func (s *session) doURL(ctx context.Context, method, u string, body any, limit int64, accept string) ([]byte, int, error) {
	tok, err := s.bearer(ctx, false, "")
	if err != nil {
		return nil, 0, err
	}
	for attempt := 0; ; attempt++ {
		data, status, err := s.api.send(ctx, method, u, map[string]string{"Authorization": "Bearer " + tok, "Accept": accept}, body, limit)
		if err != nil {
			return nil, status, err
		}
		switch {
		case status == http.StatusUnauthorized && attempt == 0:
			if tok, err = s.bearer(ctx, true, tok); err != nil {
				return nil, status, err
			}
			continue
		case status == http.StatusUnauthorized:
			return nil, status, errRevoked
		case status == http.StatusNotFound:
			return nil, status, errNotFound
		case status == http.StatusTooManyRequests:
			return nil, status, errRateLimited
		case status < 200 || status > 299:
			return nil, status, &statusError{status}
		}
		return data, status, nil
	}
}
