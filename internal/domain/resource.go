package domain

import (
	"errors"
	"time"
)

// AllocID identifies a resource allocation request.
type AllocID string

// ResourceType is the kind of shared resource being booked.
type ResourceType string

const (
	ResourceVehicle  ResourceType = "vehicle"
	ResourceDrone    ResourceType = "drone"
	ResourceTerminal ResourceType = "terminal"
)

// AllocationStatus is the lifecycle of a booking request.
type AllocationStatus string

const (
	AllocRequested AllocationStatus = "requested"
	AllocConfirmed AllocationStatus = "confirmed"
	AllocRejected  AllocationStatus = "rejected"
	AllocReleased  AllocationStatus = "released"
)

// Allocation books a single resource for a patrol group over [StartAt, EndAt).
type Allocation struct {
	ID           AllocID          `json:"id"`
	Type         ResourceType     `json:"type"`
	ResourceID   string           `json:"resource_id"`
	GroupID      string           `json:"group_id"`
	StartAt      time.Time        `json:"start_at"`
	EndAt        time.Time        `json:"end_at"`
	Status       AllocationStatus `json:"status"`
	Authorized   bool             `json:"authorized"`
	RequestedAt  time.Time        `json:"requested_at"`
	ConfirmedAt  time.Time        `json:"confirmed_at"`
	RejectReason string           `json:"reject_reason"`
}

// Validate checks that an allocation request is well-formed before it is
// considered for confirmation.
func (a Allocation) Validate() error {
	if a.ResourceID == "" {
		return errors.New("resource_id is required")
	}
	if a.GroupID == "" {
		return errors.New("group_id is required")
	}
	if a.Type == "" {
		return errors.New("resource type is required")
	}
	if !a.StartAt.Before(a.EndAt) {
		return errors.New("start_at must be before end_at")
	}
	return nil
}

// Conflicts reports whether two allocations would double-book the same physical
// resource over overlapping time. Released or rejected allocations never
// conflict.
func (a Allocation) Conflicts(other Allocation) bool {
	if a.Type != other.Type || a.ResourceID != other.ResourceID {
		return false
	}
	if a.Status != AllocConfirmed || other.Status != AllocConfirmed {
		return false
	}
	return a.StartAt.Before(other.EndAt) && other.StartAt.Before(a.EndAt)
}

// OverlapsConfirmed reports whether the receiver's time window overlaps an
// existing confirmed booking of the same physical resource. The receiver's own
// status is ignored, so it can validate a fresh (not-yet-confirmed) request
// against the current schedule.
func (a Allocation) OverlapsConfirmed(existing Allocation) bool {
	if a.Type != existing.Type || a.ResourceID != existing.ResourceID {
		return false
	}
	if existing.Status != AllocConfirmed {
		return false
	}
	return a.StartAt.Before(existing.EndAt) && existing.StartAt.Before(a.EndAt)
}

// Confirm marks the allocation confirmed at the given time.
func (a *Allocation) Confirm(at time.Time) {
	a.Status = AllocConfirmed
	a.ConfirmedAt = at
}

// Reject marks the allocation rejected with a human-readable reason. This is
// the "提示后提交方改期" outcome when a conflict is detected.
func (a *Allocation) Reject(at time.Time, reason string) {
	a.Status = AllocRejected
	a.RejectReason = reason
}

// Release frees a confirmed allocation so the resource can be rebooked.
func (a *Allocation) Release(at time.Time) error {
	if a.Status != AllocConfirmed {
		return errors.New("only a confirmed allocation can be released")
	}
	a.Status = AllocReleased
	return nil
}

// TerminalStatus is the connectivity state of a handheld terminal.
type TerminalStatus string

const (
	TerminalOnline  TerminalStatus = "online"
	TerminalOffline TerminalStatus = "offline"
)

// Terminal models a handheld device. Its online/offline state is driven by
// heartbeats and feeds the device-disconnect recovery flow.
type Terminal struct {
	ID         TerminalID     `json:"id"`
	RangerID   RangerID       `json:"ranger_id"`
	Status     TerminalStatus `json:"status"`
	LastSeenAt time.Time      `json:"last_seen_at"`
}

// Touch records a heartbeat, marking the terminal online.
func (tm *Terminal) Touch(at time.Time) {
	tm.Status = TerminalOnline
	tm.LastSeenAt = at
}

// MarkOffline marks the terminal offline. It returns false if it was already
// offline so callers act only on the transition.
func (tm *Terminal) MarkOffline() bool {
	if tm.Status == TerminalOffline {
		return false
	}
	tm.Status = TerminalOffline
	return true
}

// Stale reports whether the terminal's last heartbeat is older than maxAge.
// A terminal that has never reported is considered stale.
func (tm Terminal) Stale(now time.Time, maxAge time.Duration) bool {
	if tm.LastSeenAt.IsZero() {
		return true
	}
	return now.Sub(tm.LastSeenAt) > maxAge
}
