package main

import (
	"net/http"
	"regexp"
	"strings"
)

// The Nature API reports no power state for TVs or for appliances taught by
// hand (learned signals), and a Remo nano has no sensor that could tell. So
// for those the panel keeps its own guess, kept in the config so every
// device sees the same one, and updated from the buttons pressed here.
//
// It is only a guess: their power buttons toggle, so a press on the physical
// remote or in the Nature app makes it drift. Tapping the state on the card
// sets it right (POST /api/appliances/{id}/power).
//
// Aircon and preset lights are not guessed; the API knows their state.

const (
	powerOn  = "on"
	powerOff = "off"
)

func togglePower(prev string) string {
	if prev == powerOn {
		return powerOff
	}
	return powerOn
}

// tvGuess maps a preset TV button to the state after pressing it. The
// broadcast and channel buttons switch most Japanese TVs on.
func tvGuess(button, prev string) string {
	switch {
	case button == "power":
		return togglePower(prev)
	case button == "input-terrestrial", button == "input-bs", button == "input-cs",
		strings.HasPrefix(button, "ch-") && button != "ch-up" && button != "ch-down":
		return powerOn
	}
	return prev
}

var (
	// Learned-signal names are free text, so these are matched loosely.
	powerName = regexp.MustCompile(`(?i)^(電源|power|on/?off|電源\s*(入|切|オン|オフ)?)$`)
	offName   = regexp.MustCompile(`(?i)^(消灯|全消灯|切|オフ|off|電源\s*(切|オフ))$`)
	onName    = regexp.MustCompile(`(?i)(点灯|全灯|常夜灯|明るさ|明|暗|調光|調色|\d+\s*%|^on$|^電源\s*(入|オン)$)`)
	// "オフタイマー", "おやすみ" and the like act later, not now.
	timerName  = regexp.MustCompile(`タイマー|timer|おやすみ|sleep`)
	tvOnSignal = regexp.MustCompile(`(?i)^(BS|CS|地デジ|地上波|地上デジタル|[0-9]{1,2})$`)
)

// signalGuess maps a learned signal to the state after sending it.
func signalGuess(app Appliance, sig Signal, prev string) string {
	name := strings.TrimSpace(sig.Name)
	switch {
	case timerName.MatchString(name):
		return prev
	case offName.MatchString(name):
		return powerOff
	case sig.Image == "ico_io" || powerName.MatchString(name):
		if strings.Contains(name, "入") || strings.HasSuffix(name, "オン") {
			return powerOn
		}
		return togglePower(prev)
	case app.Type == "TV":
		if tvOnSignal.MatchString(name) {
			return powerOn
		}
		return prev
	case onName.MatchString(name):
		return powerOn
	}
	return prev
}

// notePower records the guess for an appliance and returns it ("" when the
// appliance is not one whose state is guessed).
func (s *Server) notePower(id string, next func(prev string) string) string {
	// Most presses leave the state as it was; skip rewriting the file then.
	prev := s.cfg.Snapshot().PowerGuess[id]
	if out := next(prev); out == prev {
		return out
	}
	var out string
	_ = s.cfg.Update(func(c *Settings) {
		prev := c.PowerGuess[id]
		out = next(prev)
		if out == "" || out == prev {
			return
		}
		if c.PowerGuess == nil {
			c.PowerGuess = map[string]string{}
		}
		c.PowerGuess[id] = out
	})
	return out
}

func (s *Server) handleSetPower(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Power string `json:"power"`
	}
	if err := decodeJSON(r, &body); err != nil || (body.Power != powerOn && body.Power != powerOff) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": `power は "on" か "off" です`})
		return
	}
	p := s.notePower(r.PathValue("id"), func(string) string { return body.Power })
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "power": p})
}
