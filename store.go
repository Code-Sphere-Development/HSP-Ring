package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const accountsFile = "accounts.json"

var (
	accountIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)
	hardwareRe  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// accountID is the stable ID of an account: derived from the e-mail address
// (case-insensitive), so adding the same account twice finds the first.
func accountID(email string) string {
	h := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return hex.EncodeToString(h[:6])
}

// newHardwareID returns a random UUID (v4) for the Ring hardware ID.
func newHardwareID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// deviceRef is a device added from an account; the name is kept so the list
// can be shown while Ring is unreachable.
type deviceRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// accountEntry is a connected Ring account. The refresh token is the only
// long-lived secret; it lives in this file (mode 0600) and nowhere else.
// The password is never stored.
type accountEntry struct {
	ID       string      `json:"id"`
	Email    string      `json:"email"`
	Hardware string      `json:"hardware_id"`
	Refresh  string      `json:"refresh_token"`
	Devices  []deviceRef `json:"devices"`
}

func (e accountEntry) valid() error {
	switch {
	case !accountIDRe.MatchString(e.ID):
		return errors.New("account ID is not valid")
	case e.Email == "" || len(e.Email) > 254:
		return errors.New("e-mail address is missing or too long")
	case !hardwareRe.MatchString(e.Hardware):
		return errors.New("hardware ID is not valid")
	case e.Refresh == "" || len(e.Refresh) > 8192:
		return errors.New("refresh token is missing or too long")
	}
	for _, d := range e.Devices {
		if d.ID <= 0 {
			return errors.New("a device ID is not valid")
		}
	}
	return nil
}

func (e accountEntry) has(id int64) bool {
	for _, d := range e.Devices {
		if d.ID == id {
			return true
		}
	}
	return false
}

type storeFile struct {
	Version  int            `json:"version"`
	Accounts []accountEntry `json:"accounts"`
}

// store keeps the accounts in dir; an empty dir means no storage. It is safe
// for concurrent use.
type store struct {
	dir string
	mu  sync.Mutex
}

// load reads the accounts sorted by e-mail address; a missing file is an
// empty list. Errors never contain file contents (they hold tokens).
func (s *store) load() ([]accountEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *store) loadLocked() ([]accountEntry, error) {
	if s.dir == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, accountsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("the account file cannot be read")
	}
	var f storeFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON", accountsFile)
	}
	for _, e := range f.Accounts {
		if err := e.valid(); err != nil {
			return nil, fmt.Errorf("%s: an entry is invalid (%v)", accountsFile, err)
		}
	}
	sort.Slice(f.Accounts, func(i, j int) bool {
		return strings.ToLower(f.Accounts[i].Email) < strings.ToLower(f.Accounts[j].Email)
	})
	return f.Accounts, nil
}

// update loads the list, lets fn change it and saves the result atomically
// with mode 0600.
func (s *store) update(fn func([]accountEntry) []accountEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.loadLocked()
	if err != nil {
		return err
	}
	list = fn(list)
	if s.dir == "" {
		return errors.New("the plugin has no data directory")
	}
	raw, err := json.Marshal(storeFile{Version: 1, Accounts: list})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, accountsFile+".tmp-*")
	if err != nil {
		return errors.New("the account file cannot be written")
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return errors.New("the account file cannot be written")
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return errors.New("the account file cannot be written")
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return errors.New("the account file cannot be written")
	}
	if err := tmp.Close(); err != nil {
		return errors.New("the account file cannot be written")
	}
	if err := os.Rename(tmp.Name(), filepath.Join(s.dir, accountsFile)); err != nil {
		return errors.New("the account file cannot be written")
	}
	return nil
}

// put adds or replaces an account.
func (s *store) put(e accountEntry) error {
	if err := e.valid(); err != nil {
		return err
	}
	return s.update(func(l []accountEntry) []accountEntry {
		for i := range l {
			if l[i].ID == e.ID {
				l[i] = e
				return l
			}
		}
		return append(l, e)
	})
}

// setRefresh stores a rotated refresh token of an account that still exists.
func (s *store) setRefresh(id, refresh string) error {
	return s.update(func(l []accountEntry) []accountEntry {
		for i := range l {
			if l[i].ID == id {
				l[i].Refresh = refresh
			}
		}
		return l
	})
}

// delete removes an account.
func (s *store) delete(id string) error {
	return s.update(func(l []accountEntry) []accountEntry {
		out := l[:0]
		for _, e := range l {
			if e.ID != id {
				out = append(out, e)
			}
		}
		return out
	})
}
