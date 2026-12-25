package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestSignalGuess(t *testing.T) {
	cases := []struct {
		name, image      string
		prev, want, note string
	}{
		// The ceiling light's learned buttons.
		{"電源", "ico_io", powerOff, powerOn, "power toggles on"},
		{"電源", "ico_io", powerOn, powerOff, "power toggles off"},
		{"全灯", "", powerOff, powerOn, ""},
		{"60%", "ico_number_6", powerOff, powerOn, ""},
		{"80 %", "", "", powerOn, ""},
		{"常夜灯", "", powerOff, powerOn, ""},
		{"明", "", powerOff, powerOn, ""},
		{"暗", "", powerOff, powerOn, ""},
		{"明るさ最大", "ico_number_10", powerOff, powerOn, ""},
		{"オフタイマー", "", powerOn, powerOn, "a timer acts later"},
		{"消灯", "", powerOn, powerOff, ""},
		{"OFF", "", powerOn, powerOff, ""},
		{"電源切", "", powerOn, powerOff, ""},
		{"電源入", "", powerOff, powerOn, ""},
		{"電源入", "", powerOn, powerOn, "電源入 does not toggle"},
		// A fan taught by hand: only its power button counts.
		{"首振り", "", powerOn, powerOn, ""},
	}
	for _, c := range cases {
		got := signalGuess(Signal{Name: c.name, Image: c.image}, c.prev)
		if got != c.want {
			t.Errorf("signalGuess(%q, prev %q) = %q, want %q %s", c.name, c.prev, got, c.want, c.note)
		}
	}
}

func TestNotePowerPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: cfg}

	if got := s.notePower("ir-1", func(p string) string { return signalGuess(Signal{Name: "電源"}, p) }); got != powerOn {
		t.Fatalf("first power press = %q, want on", got)
	}
	if got := s.notePower("ir-1", func(p string) string { return signalGuess(Signal{Name: "首振り"}, p) }); got != powerOn {
		t.Fatalf("unrelated press = %q, want on unchanged", got)
	}

	// A fresh load of the same file sees the guess.
	again, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Snapshot().PowerGuess["ir-1"]; got != powerOn {
		t.Fatalf("after reload = %q, want on", got)
	}

	// Snapshots are copies: changing one must not touch the config.
	snap := again.Snapshot()
	snap.PowerGuess["ir-1"] = powerOff
	if got := again.Snapshot().PowerGuess["ir-1"]; got != powerOn {
		t.Fatalf("snapshot aliased the config map: %q", got)
	}
}

func TestHandleSetPower(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: cfg, cloud: NewCloud(cfg)}
	h := s.routes()

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/appliances/light-9/power", strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := post(`{"power":"on"}`); rec.Code != http.StatusOK {
		t.Fatalf("set on: %d %s", rec.Code, rec.Body)
	}
	if got := cfg.Snapshot().PowerGuess["light-9"]; got != powerOn {
		t.Fatalf("stored %q, want on", got)
	}
	if rec := post(`{"power":"maybe"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad value: %d, want 400", rec.Code)
	}
}

// TVs are left out: pressing their buttons must not store or report a state.
func TestTVPowerIsNotStored(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{}"))
	}))
	defer upstream.Close()
	defer func(old string) { cloudBase = old }(cloudBase)
	cloudBase = upstream.URL

	dir := t.TempDir()
	cfg, err := LoadConfig(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg.Update(func(c *Settings) { c.Token = "t" })
	s := &Server{cfg: cfg, cloud: NewCloud(cfg), history: OpenHistory(dir)}
	s.cloud.cache = []Appliance{
		{ID: "tv", Type: "TV", Signals: []Signal{{ID: "tv-power", Name: "電源", Image: "ico_io"}}},
		{ID: "light", Type: "IR", Signals: []Signal{{ID: "light-power", Name: "電源", Image: "ico_io"}}},
	}
	h := s.routes()
	for path, body := range map[string]string{
		"/api/appliances/tv/tv":         `{"button":"power"}`,
		"/api/signals/tv-power/send":    `{}`,
		"/api/signals/light-power/send": `{}`,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	guess := cfg.Snapshot().PowerGuess
	if _, ok := guess["tv"]; ok || guess["light"] != powerOn {
		t.Errorf("stored guesses: %v, want only the light", guess)
	}
	// The presses themselves still go into the history.
	if n := count(s.history, sourcePanel); n != 3 {
		t.Errorf("%d history entries, want 3", n)
	}
}
