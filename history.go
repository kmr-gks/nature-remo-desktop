package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// History records what was operated, when, and from where.
//
// Presses in this panel are recorded as they happen. Operations made
// elsewhere (the Nature app, a smart speaker, Matter, ...) are found by
// comparing each appliance list with the previous one, so what can be seen is
// limited to what the Nature API reports:
//
//   - aircon: the last settings sent and exactly when (updated_at)
//   - preset TV: the selected input; preset light: power, brightness, button
//   - learned signals and other TV buttons: nothing at all
//
// Only the latest state is reported, so of two operations between checks the
// first is lost. A physical remote talks straight to the appliance and never
// reaches Nature, so it cannot be recorded either.

const (
	sourcePanel    = "panel"
	sourceExternal = "external"

	historyMax = 5000

	// How far apart two timestamps of one panel operation may be: ours when
	// the call returned, and the updated_at Nature reports for it.
	sameOperation = 30 * time.Second
)

type HistoryEntry struct {
	Time        time.Time `json:"time"`
	Source      string    `json:"source"`
	ApplianceID string    `json:"applianceId,omitempty"`
	Appliance   string    `json:"appliance"`
	// Kind says how to read Button: aircon, tv, light, signal or local.
	Kind   string `json:"kind"`
	Button string `json:"button,omitempty"`
	// Before and After are the state around the operation, where known.
	Before *ObservedState `json:"before,omitempty"`
	After  *ObservedState `json:"after,omitempty"`
	// Client is the device that pressed the button, for panel operations.
	Client string `json:"client,omitempty"`
	Error  string `json:"error,omitempty"`
	// Since is set when only a range is known: the operation happened after
	// Since and no later than Time.
	Since *time.Time `json:"since,omitempty"`
}

// ObservedState is the part of an appliance the API reports as its state.
type ObservedState struct {
	Button     string `json:"button,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Temp       string `json:"temp,omitempty"`
	TempUnit   string `json:"tempUnit,omitempty"`
	Vol        string `json:"vol,omitempty"`
	Dir        string `json:"dir,omitempty"`
	DirH       string `json:"dirh,omitempty"`
	Input      string `json:"input,omitempty"`
	Power      string `json:"power,omitempty"`
	Brightness string `json:"brightness,omitempty"`
	LastButton string `json:"lastButton,omitempty"`
	UpdatedAt  string `json:"updatedAt,omitempty"`
}

func airconState(s AirconSettings) ObservedState {
	return ObservedState{Button: s.Button, Mode: s.Mode, Temp: s.Temp, TempUnit: s.TempUnit,
		Vol: s.Vol, Dir: s.Dir, DirH: s.DirH, UpdatedAt: s.UpdatedAt}
}

// observe returns the state the API reports for an appliance, and false for
// those it reports nothing about.
func observe(a Appliance) (kind string, st ObservedState, ok bool) {
	switch {
	case a.Type == "AC" && a.Settings != nil:
		return "aircon", airconState(*a.Settings), true
	case a.TV != nil && a.TV.State != nil:
		return "tv", ObservedState{Input: a.TV.State.Input}, true
	case a.Light != nil && a.Light.State != nil:
		s := a.Light.State
		return "light", ObservedState{Power: s.Power, Brightness: s.Brightness, LastButton: s.LastButton}, true
	}
	return "", ObservedState{}, false
}

// seenState is the last known state of an appliance, kept on disk so a change
// made while the panel was not running is still noticed.
type seenState struct {
	State ObservedState `json:"state"`
	At    time.Time     `json:"at"`
}

type History struct {
	mu       sync.Mutex
	path     string // one JSON object per line, oldest first
	seenPath string
	entries  []HistoryEntry
	seen     map[string]seenState
	checked  time.Time

	// Panel operations in progress and just finished, by appliance ID, so
	// their own effect is not mistaken for someone else's.
	busy     map[string]int
	finished map[string]time.Time
	adopt    map[string]bool
}

// OpenHistory loads the history kept next to the config file.
func OpenHistory(dir string) *History {
	h := &History{
		path:     filepath.Join(dir, "history.jsonl"),
		seenPath: filepath.Join(dir, "history-state.json"),
		seen:     map[string]seenState{},
		busy:     map[string]int{},
		finished: map[string]time.Time{},
		adopt:    map[string]bool{},
	}
	if b, err := os.ReadFile(h.path); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			// A line cut short by a crash is skipped, not fatal.
			var e HistoryEntry
			if json.Unmarshal(sc.Bytes(), &e) == nil && !e.Time.IsZero() {
				h.entries = append(h.entries, e)
			}
		}
	}
	if len(h.entries) > historyMax {
		h.trimLocked()
	}
	if b, err := os.ReadFile(h.seenPath); err == nil {
		var seen map[string]seenState
		if json.Unmarshal(b, &seen) == nil && seen != nil {
			h.seen = seen
		}
	}
	return h
}

func (h *History) addLocked(e HistoryEntry) {
	h.entries = append(h.entries, e)
	// Trim in batches: rewriting the file for every entry past the limit
	// would be wasteful.
	if len(h.entries) > historyMax+historyMax/10 {
		h.trimLocked()
		return
	}
	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	f, err := os.OpenFile(h.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		_, err = f.Write(append(line, '\n'))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		log.Printf("操作履歴を保存できません: %v", err)
	}
}

func (h *History) trimLocked() {
	h.entries = append([]HistoryEntry(nil), h.entries[len(h.entries)-historyMax:]...)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, e := range h.entries {
		_ = enc.Encode(e)
	}
	if err := writeFileAtomic(h.path, buf.Bytes()); err != nil {
		log.Printf("操作履歴を保存できません: %v", err)
	}
}

func (h *History) saveSeenLocked() {
	b, err := json.Marshal(h.seen)
	if err == nil {
		err = writeFileAtomic(h.seenPath, b)
	}
	if err != nil {
		log.Printf("操作履歴の状態を保存できません: %v", err)
	}
}

// Begin marks a panel operation on an appliance as in progress. The returned
// function finishes it: it records the entry and, when the operation returned
// the new state, takes that as the state last seen.
func (h *History) Begin(id string) (finish func(e HistoryEntry)) {
	h.mu.Lock()
	h.busy[id]++
	h.mu.Unlock()
	return func(e HistoryEntry) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.busy[id]--; h.busy[id] <= 0 {
			delete(h.busy, id)
		}
		now := time.Now()
		h.finished[id] = now
		e.Time, e.Source = now, sourcePanel
		switch {
		case e.After != nil:
			if prev, ok := h.seen[id]; ok && e.Before == nil {
				st := prev.State
				e.Before = &st
			}
			h.seen[id] = seenState{State: *e.After, At: now}
			delete(h.adopt, id)
			h.saveSeenLocked()
		case id != "":
			// The result is unknown; take whatever is reported next as ours.
			h.adopt[id] = true
		}
		h.addLocked(e)
	}
}

// Observe compares a freshly fetched list with the state last seen, and
// records what changed without this panel doing it. started is when the
// request was sent.
func (h *History) Observe(list []Appliance, started time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	changed := false
	for _, a := range list {
		kind, st, ok := observe(a)
		if !ok {
			continue
		}
		// A list that overlaps a panel operation may show the state from
		// before or after it; leave it to the next check. The same instant
		// counts as overlapping: the Windows clock ticks coarsely.
		if h.busy[a.ID] > 0 || !h.finished[a.ID].Before(started) {
			continue
		}
		prev, known := h.seen[a.ID]
		adopt := h.adopt[a.ID]
		delete(h.adopt, a.ID)
		if known && prev.State == st {
			prev.At = now
			h.seen[a.ID] = prev
			continue
		}
		h.seen[a.ID] = seenState{State: st, At: now}
		changed = true
		if !known || adopt {
			continue
		}
		// One updated_at is one operation, however its fields are spelled.
		if st.UpdatedAt != "" && st.UpdatedAt == prev.State.UpdatedAt {
			continue
		}

		e := HistoryEntry{Time: now, Source: sourceExternal, ApplianceID: a.ID, Appliance: a.Nickname, Kind: kind}
		before, after := prev.State, st
		e.Before, e.After = &before, &after
		if t, err := time.Parse(time.RFC3339, st.UpdatedAt); err == nil {
			// Same settings, stamped around our own operation: that was us.
			b, c := before, after
			b.UpdatedAt, c.UpdatedAt = "", ""
			if d := t.Sub(h.finished[a.ID]); b == c && d.Abs() < sameOperation {
				continue
			}
			e.Time = t
		} else {
			since := prev.At
			e.Since = &since
		}
		h.addLocked(e)
		log.Printf("パネル以外からの操作を検出: %s（%s）", a.Nickname, e.Time.Local().Format("2006/01/02 15:04:05"))
	}
	h.checked = now
	if changed {
		h.saveSeenLocked()
	}
}

// List returns up to limit entries, newest first.
func (h *History) List(limit int, source string) (out []HistoryEntry, checked time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out = []HistoryEntry{}
	for _, e := range h.entries {
		if source == "" || e.Source == source {
			out = append(out, e)
		}
	}
	// External changes are found after the fact, so file order is not quite
	// time order.
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, h.checked
}

// ---------------------------------------------------------------------------
// Watching for operations made elsewhere
// ---------------------------------------------------------------------------

// Requests left alone for button presses: checking pauses below this, which
// also keeps several panels on one account from using up the limit together.
const watchReserve = 10

// watch keeps the appliance list fresh so that operations made elsewhere are
// noticed even with no browser open. The comparison itself happens on every
// fetch (Cloud.onList), whoever asked for it.
func (s *Server) watch(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	var retryAt time.Time
	for {
		rl := s.cloud.RateLimit()
		low := rl.Limit > 0 && rl.Remaining < watchReserve && time.Now().Before(rl.Reset)
		if s.cfg.Snapshot().Token != "" && !low && time.Now().After(retryAt) {
			// Slightly under the interval, so a list a browser just fetched
			// is used instead of fetching again.
			_, stale, err := s.cloud.Appliances(ctx, every*4/5)
			if stale || err != nil {
				retryAt = time.Now().Add(2 * time.Minute)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ---------------------------------------------------------------------------
// HTTP
// ---------------------------------------------------------------------------

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit < 1 || limit > historyMax {
		limit = 200
	}
	entries, checked := s.history.List(limit, r.URL.Query().Get("source"))
	resp := map[string]any{"entries": entries, "watchSeconds": int(s.watchEvery.Seconds())}
	if !checked.IsZero() {
		resp["checkedAt"] = checked
	}
	writeJSON(w, http.StatusOK, resp)
}

// errText is the error to record, "" for none.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// clientName describes who sent a request, e.g. "iPhone (192.168.1.20)".
func clientName(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return "この PC"
	}
	ua := r.UserAgent()
	for _, d := range [][2]string{
		// Android and iPhone agents also mention Linux and Mac OS X.
		{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"},
		{"Windows", "Windows"}, {"Macintosh", "Mac"}, {"Linux", "Linux"},
	} {
		if strings.Contains(ua, d[0]) {
			return d[1] + " (" + host + ")"
		}
	}
	return host
}
