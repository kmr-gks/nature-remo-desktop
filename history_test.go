package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Longer than one step of the Windows clock (about 16 ms).
const clockTick = 40 * time.Millisecond

func TestObserveSameInstantAsPanelOperation(t *testing.T) {
	h := OpenHistory(t.TempDir())
	base := time.Now().Add(-time.Hour)
	h.Observe(acList("power-off", "warm", "20", base), time.Now())
	after := observeOne(acList("", "warm", "20", time.Now()))
	h.Begin("ac")(HistoryEntry{ApplianceID: "ac", Kind: "aircon", After: &after})
	h.Observe(acList("power-off", "warm", "20", base), h.finished["ac"])
	if n := count(h, sourceExternal); n != 0 {
		t.Errorf("a list requested the instant our operation ended counted as external")
	}
}

func acList(button, mode, temp string, at time.Time) []Appliance {
	return []Appliance{{ID: "ac", Nickname: "エアコン", Type: "AC", Settings: &AirconSettings{
		Button: button, Mode: mode, Temp: temp, UpdatedAt: at.UTC().Format(time.RFC3339)}}}
}

func tvList(input string) []Appliance {
	a := Appliance{ID: "tv", Nickname: "テレビ", Type: "TV"}
	a.TV = &struct {
		Buttons []Button `json:"buttons"`
		State   *struct {
			Input string `json:"input"`
		} `json:"state"`
	}{State: &struct {
		Input string `json:"input"`
	}{input}}
	return []Appliance{a}
}

func count(h *History, source string) int {
	es, _ := h.List(historyMax, source)
	return len(es)
}

// The case this exists for: the aircon starts by itself and is then stopped
// from the phone.
func TestObserveExternalAircon(t *testing.T) {
	dir := t.TempDir()
	h := OpenHistory(dir)
	base := time.Now().Add(-time.Hour).Truncate(time.Second)

	h.Observe(acList("power-off", "warm", "20", base), time.Now())
	if n := count(h, ""); n != 0 {
		t.Fatalf("the first look recorded %d entries", n)
	}
	h.Observe(acList("power-off", "warm", "20", base), time.Now())
	on := base.Add(10 * time.Minute)
	h.Observe(acList("", "auto", "24", on), time.Now())
	h.Observe(acList("power-off", "auto", "24", on.Add(time.Minute)), time.Now())

	es, checked := h.List(10, sourceExternal)
	if len(es) != 2 || checked.IsZero() {
		t.Fatalf("got %d external entries, want 2", len(es))
	}
	started := es[1]
	if !started.Time.Equal(on) || started.After.Mode != "auto" || started.Before.Mode != "warm" || started.Since != nil {
		t.Errorf("start recorded as %+v", started)
	}
	if es[0].After.Button != "power-off" {
		t.Errorf("newest entry is not the stop: %+v", es[0].After)
	}

	// A change made while the panel was not running is still found.
	again := OpenHistory(dir)
	if n := count(again, ""); n != 2 {
		t.Fatalf("reloaded %d entries, want 2", n)
	}
	again.Observe(acList("", "cool", "27", on.Add(5*time.Minute)), time.Now())
	if n := count(again, sourceExternal); n != 3 {
		t.Errorf("change across a restart: %d entries, want 3", n)
	}
}

func TestObserveSameSettingsResent(t *testing.T) {
	h := OpenHistory(t.TempDir())
	base := time.Now().Add(-time.Hour)
	h.Observe(acList("", "warm", "20", base), time.Now())
	h.Observe(acList("", "warm", "20", base.Add(time.Minute)), time.Now())
	if n := count(h, sourceExternal); n != 1 {
		t.Errorf("identical settings sent again: %d entries, want 1", n)
	}
}

func TestPanelOperationIsNotExternal(t *testing.T) {
	h := OpenHistory(t.TempDir())
	base := time.Now().Add(-time.Hour)
	h.Observe(acList("power-off", "warm", "20", base), time.Now())

	fetchStarted := time.Now()
	finish := h.Begin("ac")
	now := time.Now()
	h.Observe(acList("", "warm", "21", now), fetchStarted) // sees it mid-flight
	after := observeOne(acList("", "warm", "21", now))
	finish(HistoryEntry{ApplianceID: "ac", Kind: "aircon", After: &after})
	h.Observe(acList("power-off", "warm", "20", base), fetchStarted) // late, old answer

	time.Sleep(clockTick)
	h.Observe(acList("", "warm", "21", now), time.Now())
	// Nature may stamp it slightly differently in the list.
	h.Observe(acList("", "warm", "21", now.Add(2*time.Second)), time.Now())
	if n := count(h, sourceExternal); n != 0 {
		t.Fatalf("own operation recorded as external %d times", n)
	}
	es, _ := h.List(10, sourcePanel)
	if len(es) != 1 || es[0].Before == nil || es[0].Before.Button != "power-off" {
		t.Fatalf("panel entry: %+v", es)
	}

	// Someone else changing it right afterwards still counts.
	h.Observe(acList("", "auto", "24", now.Add(5*time.Second)), time.Now())
	if n := count(h, sourceExternal); n != 1 {
		t.Errorf("external change after ours: %d entries, want 1", n)
	}
}

func observeOne(list []Appliance) ObservedState {
	_, st, _ := observe(list[0])
	return st
}

func TestObserveTVInput(t *testing.T) {
	h := OpenHistory(t.TempDir())
	h.Observe(tvList("t"), time.Now())
	h.Begin("tv")(HistoryEntry{ApplianceID: "tv", Kind: "tv", Button: "input-bs"})
	time.Sleep(clockTick)
	h.Observe(tvList("bs"), time.Now())
	if n := count(h, sourceExternal); n != 0 {
		t.Fatalf("our own input change counted as external")
	}
	h.Observe(tvList("cs"), time.Now())
	es, _ := h.List(10, sourceExternal)
	if len(es) != 1 || es[0].After.Input != "cs" || es[0].Since == nil {
		t.Fatalf("external input change: %+v", es)
	}
}

func TestHistoryFile(t *testing.T) {
	dir := t.TempDir()
	h := OpenHistory(dir)
	for i := 0; i < historyMax+historyMax/10+1; i++ {
		h.addLocked(HistoryEntry{Time: time.Unix(int64(i+1), 0), Source: sourcePanel})
	}
	if n := count(h, ""); n != historyMax {
		t.Errorf("kept %d entries, want %d", n, historyMax)
	}
	path := filepath.Join(dir, "history.jsonl")
	b, _ := os.ReadFile(path)
	if n := strings.Count(string(b), "\n"); n != historyMax {
		t.Errorf("file has %d lines, want %d", n, historyMax)
	}
	// A half-written last line must not lose the rest.
	_ = os.WriteFile(path, append(b, `{"time":"20`...), 0o600)
	if n := count(OpenHistory(dir), ""); n != historyMax {
		t.Errorf("after a broken line: %d entries", n)
	}
}

func TestClientName(t *testing.T) {
	for _, c := range [][3]string{
		{"127.0.0.1:5000", "Macintosh", "この PC"},
		{"192.168.1.20:5000", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)", "iPhone (192.168.1.20)"},
		{"192.168.1.21:5000", "Mozilla/5.0 (Linux; Android 15)", "Android (192.168.1.21)"},
		{"192.168.1.22:5000", "curl/8", "192.168.1.22"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c[0]
		r.Header.Set("User-Agent", c[1])
		if got := clientName(r); got != c[2] {
			t.Errorf("clientName(%s) = %q, want %q", c[0], got, c[2])
		}
	}
}
