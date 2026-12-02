package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testEntry() accountEntry {
	return accountEntry{ID: accountID(testEmail), Email: testEmail, Hardware: newHardwareID(), Refresh: "refresh-secret-1",
		Devices: []deviceRef{{ID: 5, Name: "B"}, {ID: 3, Name: "A"}}}
}

func TestAccountIDIsStableAndCaseInsensitive(t *testing.T) {
	if accountID("Anna@Example.com ") != accountID("anna@example.com") || !accountIDRe.MatchString(accountID("x@y")) {
		t.Error("account ID")
	}
	if accountID("a@b") == accountID("c@d") {
		t.Error("collision")
	}
	if h := newHardwareID(); !hardwareRe.MatchString(h) || h == newHardwareID() {
		t.Errorf("hardware ID %s", h)
	}
}

func TestStoreRoundTripPermissionsAndSecrets(t *testing.T) {
	dir := t.TempDir()
	s := &store{dir: dir}
	if list, err := s.load(); err != nil || len(list) != 0 {
		t.Fatalf("empty: %v %v", list, err)
	}
	e := testEntry()
	if err := s.put(e); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, accountsFile))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode: %v %v", st, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp-*")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
	// A second instance reads what the first wrote.
	list, err := (&store{dir: dir}).load()
	if err != nil || len(list) != 1 || list[0].Refresh != "refresh-secret-1" || len(list[0].Devices) != 2 || list[0].Email != testEmail {
		t.Fatalf("round trip: %+v %v", list, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, accountsFile))
	if strings.Contains(string(raw), "password") {
		t.Error("the file has a password field")
	}

	// Replace, rotate the token, add a second account, delete.
	e.Devices = append(e.Devices, deviceRef{ID: 9, Name: "C"})
	if err := s.put(e); err != nil {
		t.Fatal(err)
	}
	if err := s.setRefresh(e.ID, "refresh-secret-2"); err != nil {
		t.Fatal(err)
	}
	other := accountEntry{ID: accountID("b@b.de"), Email: "b@b.de", Hardware: newHardwareID(), Refresh: "r", Devices: []deviceRef{{ID: 1, Name: "x"}}}
	if err := s.put(other); err != nil {
		t.Fatal(err)
	}
	list, _ = s.load()
	if len(list) != 2 || list[0].Email != testEmail || list[0].Refresh != "refresh-secret-2" || len(list[0].Devices) != 3 {
		t.Fatalf("after update: %+v", list)
	}
	if err := s.delete(e.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.load(); len(list) != 1 || list[0].ID != other.ID {
		t.Errorf("after delete: %+v", list)
	}
	// setRefresh of a vanished account does not bring it back.
	_ = s.setRefresh(e.ID, "zombie")
	if list, _ = s.load(); len(list) != 1 {
		t.Errorf("zombie account: %+v", list)
	}
}

func TestStoreRejectsInvalidEntriesWithoutLeakingContents(t *testing.T) {
	dir := t.TempDir()
	s := &store{dir: dir}
	bad := testEntry()
	bad.Refresh = ""
	if s.put(bad) == nil {
		t.Error("an entry without a token was saved")
	}
	bad = testEntry()
	bad.Hardware = "nope"
	if s.put(bad) == nil {
		t.Error("an entry with a bad hardware ID was saved")
	}
	if err := os.WriteFile(filepath.Join(dir, accountsFile), []byte(`{"version":1,"accounts":[{"id":"zz","email":"a@b","refresh_token":"topsecret"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := s.load()
	if err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Errorf("error %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, accountsFile), []byte(`{not json topsecret`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.load(); err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Errorf("error %v", err)
	}
	if (&store{}).put(testEntry()) == nil {
		t.Error("saving without a data directory succeeded")
	}
}

func TestConfigParsing(t *testing.T) {
	good := map[string]config{
		``:                                      {60, 5},
		`null`:                                  {60, 5},
		`{}`:                                    {60, 5},
		`{"poll_seconds":120}`:                  {120, 5},
		`{"poll_seconds":30,"event_seconds":3}`: {30, 3},
	}
	for in, want := range good {
		got, err := parseConfig([]byte(in))
		if err != nil || got != want {
			t.Errorf("%q: %+v %v", in, got, err)
		}
	}
	for _, in := range []string{`{"poll_seconds":5}`, `{"poll_seconds":99999}`, `{"event_seconds":1}`, `{"event_seconds":61}`, `[1]`, `{"poll_seconds":"x"}`} {
		got, err := parseConfig([]byte(in))
		if err == nil || got.PollSeconds != defaultPollSeconds || got.EventSeconds != defaultEventSeconds {
			t.Errorf("%q: %+v %v", in, got, err)
		}
	}
}
