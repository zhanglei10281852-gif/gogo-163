package domain

import (
	"errors"
	"strconv"
	"time"
)

// Identifier types keep the domain strongly typed.
type (
	RouteID    string
	TaskID     string
	RangerID   string
	StationID  string
	TerminalID string
	ReportID   string
)

// Route is a planned patrol line for a grid cell, defined by an ordered path.
type Route struct {
	ID   RouteID `json:"id"`
	Name string  `json:"name"`
	Grid string  `json:"grid"`
	Path []Coord `json:"path"`
}

// TaskStatus is the lifecycle state of a patrol task.
type TaskStatus string

const (
	TaskPending     TaskStatus = "pending"     // assigned, not yet started
	TaskInProgress  TaskStatus = "in_progress" // ranger has begun patrolling
	TaskCompleted   TaskStatus = "completed"   // ranger finished, pending report
	TaskInterrupted TaskStatus = "interrupted" // device lost mid-patrol
)

// Photo carries a location-and-timestamp-stamped image captured on a terminal.
type Photo struct {
	Data  []byte    `json:"data"`
	Coord Coord     `json:"coord"`
	At    time.Time `json:"at"`
}

// WarningType flags a rule violation recorded during a check-in.
type WarningType string

const (
	WarningInterval  WarningType = "interval_violation" // gap > 15 min
	WarningDeviation WarningType = "deviation"          // > 50 m off route
)

// Warning records a soft violation detected while processing a check-in.
type Warning struct {
	Type    WarningType `json:"type"`
	TaskID  TaskID      `json:"task_id"`
	At      time.Time   `json:"at"`
	Message string      `json:"message"`
}

// CheckIn is a single timestamped position report from a handheld terminal.
// ClientRef provides idempotency for offline retransmission / dedup.
type CheckIn struct {
	ClientRef string    `json:"client_ref"`
	TaskID    TaskID    `json:"task_id"`
	Coord     Coord     `json:"coord"`
	At        time.Time `json:"at"`
	Photo     *Photo    `json:"photo,omitempty"`
}

// Task is the aggregate root for a patrol assignment. It owns its check-ins,
// detected warnings, and the device-link state used by recovery.
type Task struct {
	ID               TaskID     `json:"id"`
	RouteID          RouteID    `json:"route_id"`
	RangerID         RangerID   `json:"ranger_id"`
	StationID        StationID  `json:"station_id"`
	Grid             string     `json:"grid"`
	VehicleID        string     `json:"vehicle_id"`
	TerminalID       TerminalID `json:"terminal_id"`
	Authorized       bool       `json:"authorized"`
	Status           TaskStatus `json:"status"`
	AssignedAt       time.Time  `json:"assigned_at"`
	StartedAt        time.Time  `json:"started_at"`
	CompletedAt      time.Time  `json:"completed_at"`
	CheckIns         []CheckIn  `json:"check_ins"`
	Warnings         []Warning  `json:"warnings"`
	DeviceOnline     bool       `json:"device_online"`
	LastCoord        Coord      `json:"last_coord"`
	LastSeenAt       time.Time  `json:"last_seen_at"`
	TakeoverSegments []Coord    `json:"takeover_segments,omitempty"`
}

// CheckInPolicy bundles the tunable thresholds for validating a check-in.
type CheckInPolicy struct {
	MaxInterval     time.Duration
	DeviationMeters float64
}

// DefaultCheckInPolicy reflects the business rules: 15 minute max interval and
// 50 metre route tolerance.
func DefaultCheckInPolicy() CheckInPolicy {
	return CheckInPolicy{MaxInterval: 15 * time.Minute, DeviationMeters: 50}
}

// AddCheckIn applies a check-in to the task aggregate. It is idempotent on
// ClientRef, performs the state transition pending->in_progress, and records
// interval/deviation warnings. It returns added=false when the check-in was a
// duplicate so callers can implement offline dedup transparently.
func (t *Task) AddCheckIn(ci CheckIn, route Route, policy CheckInPolicy) (added bool, warnings []Warning, err error) {
	if t.Status == TaskCompleted || t.Status == TaskInterrupted {
		return false, nil, errors.New("task is not active; check-ins rejected")
	}
	if ci.ClientRef != "" {
		for _, ex := range t.CheckIns {
			if ex.ClientRef == ci.ClientRef {
				return false, nil, nil // idempotent: already stored
			}
		}
	}
	if ci.At.IsZero() {
		return false, nil, errors.New("check-in timestamp is required")
	}
	if t.Status == TaskPending {
		t.Status = TaskInProgress
		t.StartedAt = ci.At
	}
	t.DeviceOnline = true
	t.LastSeenAt = ci.At
	t.LastCoord = ci.Coord

	if len(t.CheckIns) > 0 {
		prev := t.CheckIns[len(t.CheckIns)-1]
		gap := ci.At.Sub(prev.At)
		if gap > policy.MaxInterval && gap > 0 {
			w := Warning{
				Type: WarningInterval, TaskID: t.ID, At: ci.At,
				Message: "check-in gap exceeds " + policy.MaxInterval.String(),
			}
			warnings = append(warnings, w)
		}
	}
	if len(route.Path) > 0 {
		dev := MinDistanceToPath(ci.Coord, route.Path)
		if dev > policy.DeviationMeters {
			warnings = append(warnings, Warning{
				Type: WarningDeviation, TaskID: t.ID, At: ci.At,
				Message: "position deviated from route by " + formatMeters(dev),
			})
		}
	}
	t.CheckIns = append(t.CheckIns, ci)
	t.Warnings = append(t.Warnings, warnings...)
	return true, warnings, nil
}

// Complete transitions an in-progress task to completed.
func (t *Task) Complete(at time.Time) error {
	if t.Status != TaskInProgress {
		return errors.New("only an in_progress task can be completed")
	}
	t.Status = TaskCompleted
	t.CompletedAt = at
	t.DeviceOnline = false
	return nil
}

// MarkDeviceOffline flags the terminal link as lost. It returns false if the
// device was already offline, allowing callers to act only on the transition.
func (t *Task) MarkDeviceOffline() bool {
	if !t.DeviceOnline {
		return false
	}
	t.DeviceOnline = false
	return true
}

// MarkDeviceOnline restores the link (e.g. on a heartbeat after recovery).
func (t *Task) MarkDeviceOnline(at time.Time) {
	t.DeviceOnline = true
	t.LastSeenAt = at
}

// Interrupt marks the task interrupted so it leaves the active set and the
// recovery worker will not reprocess it.
func (t *Task) Interrupt(at time.Time) error {
	if t.Status != TaskInProgress {
		return errors.New("only an in_progress task can be interrupted")
	}
	t.Status = TaskInterrupted
	t.DeviceOnline = false
	t.CompletedAt = at
	return nil
}

// ReportStatus is the lifecycle of a patrol report.
type ReportStatus string

const (
	ReportDraft     ReportStatus = "draft"
	ReportSubmitted ReportStatus = "submitted"
	ReportApproved  ReportStatus = "approved"
	ReportRejected  ReportStatus = "rejected"
)

// Report is a ranger's written summary of a completed patrol, reviewed by the
// station chief.
type Report struct {
	ID          ReportID     `json:"id"`
	TaskID      TaskID       `json:"task_id"`
	RangerID    RangerID     `json:"ranger_id"`
	StationID   StationID    `json:"station_id"`
	Photos      []Photo      `json:"photos"`
	Note        string       `json:"note"`
	Status      ReportStatus `json:"status"`
	SubmittedAt time.Time    `json:"submitted_at"`
	ReviewedBy  StationID    `json:"reviewed_by"`
	ReviewedAt  time.Time    `json:"reviewed_at"`
	ReviewNote  string       `json:"review_note"`
}

// Submit transitions a draft report to submitted.
func (r *Report) Submit(at time.Time) error {
	if r.Status != ReportDraft {
		return errors.New("report already submitted or reviewed")
	}
	r.Status = ReportSubmitted
	r.SubmittedAt = at
	return nil
}

// Review records the chief's decision on a submitted report.
func (r *Report) Review(chief StationID, at time.Time, approved bool, note string) error {
	if r.Status != ReportSubmitted {
		return errors.New("only a submitted report can be reviewed")
	}
	r.ReviewedBy = chief
	r.ReviewedAt = at
	r.ReviewNote = note
	if approved {
		r.Status = ReportApproved
	} else {
		r.Status = ReportRejected
	}
	return nil
}

func formatMeters(m float64) string {
	return strconv.FormatFloat(m, 'f', 1, 64) + "m"
}
