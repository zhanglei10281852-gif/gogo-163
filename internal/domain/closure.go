package domain

import "time"

// ClosureID identifies a closure / restricted-entry window.
type ClosureID string

// ClosureType describes why an area is restricted.
type ClosureType string

const (
	ClosureSeason   ClosureType = "closure_season"     // 封山期
	HighFireRiskDay ClosureType = "high_fire_risk_day" // 高火险日
)

// ClosureWindow is a time span during which non-authorized entry into the
// reserve is forbidden. Per the rules, during a closure period the system
// rejects every non-authorized entry application.
type ClosureWindow struct {
	ID             ClosureID   `json:"id"`
	Type           ClosureType `json:"type"`
	StartAt        time.Time   `json:"start_at"`
	EndAt          time.Time   `json:"end_at"`
	AuthorizedOnly bool        `json:"authorized_only"`
	Reason         string      `json:"reason"`
}

// Active returns true when t falls inside the window [start, end).
func (c ClosureWindow) Active(t time.Time) bool {
	return !t.Before(c.StartAt) && t.Before(c.EndAt)
}

// Overlaps reports whether [start,end) intersects the window.
func (c ClosureWindow) Overlaps(start, end time.Time) bool {
	return start.Before(c.EndAt) && end.After(c.StartAt)
}

// ActiveClosure returns the most specific active closure covering t, if any.
// A closure_season is preferred over a high_fire_risk_day because it is the
// stricter rule.
func ActiveClosure(t time.Time, windows []ClosureWindow) (ClosureWindow, bool) {
	var found ClosureWindow
	var ok bool
	for _, w := range windows {
		if !w.Active(t) {
			continue
		}
		if !ok || w.Type == ClosureSeason {
			found = w
			ok = true
		}
	}
	return found, ok
}

// AnyClosureOverlap reports whether [start,end) overlaps any closure window.
// It is used to reject entry applications whose duration crosses a closure.
func AnyClosureOverlap(start, end time.Time, windows []ClosureWindow) (ClosureWindow, bool) {
	for _, w := range windows {
		if w.Overlaps(start, end) {
			return w, true
		}
	}
	return ClosureWindow{}, false
}
