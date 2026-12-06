package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Window memory: position and size (screen coordinates, physical pixels),
// maximized. If the monitor the window was on is not connected, the window is
// centred on the primary monitor.

type rect struct{ L, T, R, B int32 }

func (r rect) w() int32 { return r.R - r.L }
func (r rect) h() int32 { return r.B - r.T }

type winState struct {
	Normal rect `json:"normal"` // position and size in the normal (not maximized) state
	Max    bool `json:"max"`
}

func winStatePath(dataDir string) string { return filepath.Join(dataDir, "window.json") }

func loadWinState(dataDir string) (winState, bool) {
	var s winState
	b, err := os.ReadFile(winStatePath(dataDir))
	if err != nil || json.Unmarshal(b, &s) != nil || s.Normal.w() < 200 || s.Normal.h() < 150 {
		return s, false
	}
	return s, true
}

func saveWinState(dataDir string, s winState) {
	b, _ := json.Marshal(s)
	p := winStatePath(dataDir)
	if os.WriteFile(p+".tmp", b, 0o644) == nil {
		os.Rename(p+".tmp", p)
	}
}

// fitRect: where to put the window. works = work areas of connected monitors (without the
// taskbar), primary = work area of the primary monitor.
// The window belongs to the monitor under the centre of its title bar; there it is only
// shrunk/moved to be fully visible. No such monitor → centre of the primary one.
func fitRect(saved rect, works []rect, primary rect) (rect, bool) {
	px, py := saved.L+saved.w()/2, saved.T+15
	for _, m := range works {
		if px >= m.L && px < m.R && py >= m.T && py < m.B {
			return clampInto(saved, m), true
		}
	}
	w, h := min(saved.w(), primary.w()), min(saved.h(), primary.h())
	l, t := primary.L+(primary.w()-w)/2, primary.T+(primary.h()-h)/2
	return rect{l, t, l + w, t + h}, false
}

func clampInto(r, m rect) rect {
	w, h := min(r.w(), m.w()), min(r.h(), m.h())
	l := max(m.L, min(r.L, m.R-w))
	t := max(m.T, min(r.T, m.B-h))
	return rect{l, t, l + w, t + h}
}
