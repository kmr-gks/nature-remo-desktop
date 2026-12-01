package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestTVGuess(t *testing.T) {
	cases := []struct {
		button, prev, want string
	}{
		{"power", "", powerOn}, // unknown counts as off
		{"power", powerOn, powerOff},
		{"power", powerOff, powerOn},
		// The FUNAI TV stays off when these are pressed while off.
		{"input-bs", powerOff, powerOff},
		{"input-terrestrial", "", ""},
		{"ch-4", powerOff, powerOff},
		{"ch-4", powerOn, powerOn},
		{"ch-up", powerOff, powerOff},
		{"vol-up", powerOff, powerOff},
		{"mute", powerOn, powerOn},
		{"select-input-src", "", ""},
	}
	for _, c := range cases {
		if got := tvGuess(c.button, c.prev); got != c.want {
			t.Errorf("tvGuess(%q, %q) = %q, want %q", c.button, c.prev, got, c.want)
		}
	}
}

func TestSignalGuess(t *testing.T) {
	light := Appliance{Type: "IR", Image: "ico_light"}
	tv := Appliance{Type: "TV"}
	cases := []struct {
		app              Appliance
		name, image      string
		prev, want, note string
	}{
		// The ceiling light's learned buttons.
		{light, "電源", "ico_io", powerOff, powerOn, "power toggles on"},
		{light, "電源", "ico_io", powerOn, powerOff, "power toggles off"},
		{light, "全灯", "", powerOff, powerOn, ""},
		{light, "60%", "ico_number_6", powerOff, powerOn, ""},
		{light, "80 %", "", "", powerOn, ""},
		{light, "常夜灯", "", powerOff, powerOn, ""},
		{light, "明", "", powerOff, powerOn, ""},
		{light, "暗", "", powerOff, powerOn, ""},
		{light, "明るさ最大", "ico_number_10", powerOff, powerOn, ""},
		{light, "オフタイマー", "", powerOn, powerOn, "a timer acts later"},
		{light, "消灯", "", powerOn, powerOff, ""},
		{light, "OFF", "", powerOn, powerOff, ""},
		{light, "電源切", "", powerOn, powerOff, ""},
		{light, "電源入", "", powerOff, powerOn, ""},
		{light, "電源入", "", powerOn, powerOn, "電源入 does not toggle"},
		// The TV's learned buttons.
		{tv, "BS", "ico_io", powerOff, powerOff, "not a power button despite the image"},
		{tv, "CS", "", powerOff, powerOff, ""},
		{tv, "電源", "ico_io", powerOff, powerOn, "a learned power button still toggles"},
		{tv, "録画一覧", "ico_input", powerOff, powerOff, ""},
		{tv, "リンク", "", powerOn, powerOn, ""},
		{tv, "おやすみ", "", powerOn, powerOn, "sleep timer"},
		{tv, "字幕", "", powerOn, powerOn, ""},
		// A fan taught by hand: only its power button counts.
		{Appliance{Type: "IR"}, "首振り", "", powerOn, powerOn, ""},
	}
	for _, c := range cases {
		got := signalGuess(c.app, Signal{Name: c.name, Image: c.image}, c.prev)
		if got != c.want {
			t.Errorf("signalGuess(%s %q, prev %q) = %q, want %q %s", c.app.Type, c.name, c.prev, got, c.want, c.note)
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

	if got := s.notePower("tv-1", func(p string) string { return tvGuess("power", p) }); got != powerOn {
		t.Fatalf("first power press = %q, want on", got)
	}
	if got := s.notePower("tv-1", func(p string) string { return tvGuess("vol-up", p) }); got != powerOn {
		t.Fatalf("volume press = %q, want on unchanged", got)
	}

	// A fresh load of the same file sees the guess.
	again, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Snapshot().PowerGuess["tv-1"]; got != powerOn {
		t.Fatalf("after reload = %q, want on", got)
	}

	// Snapshots are copies: changing one must not touch the config.
	snap := again.Snapshot()
	snap.PowerGuess["tv-1"] = powerOff
	if got := again.Snapshot().PowerGuess["tv-1"]; got != powerOn {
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
