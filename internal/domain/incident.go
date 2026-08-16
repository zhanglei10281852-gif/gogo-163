package domain

import (
	"errors"
	"time"
)

// IncidentID identifies an emergency report.
type IncidentID string

// IncidentType is the category of emergency being reported.
type IncidentType string

const (
	IncidentFire     IncidentType = "fire"     // 火情
	IncidentPoaching IncidentType = "poaching" // 盗猎
	IncidentPest     IncidentType = "pest"     // 病虫害
)

// IncidentStatus is the lifecycle of an emergency report.
type IncidentStatus string

const (
	IncidentReported     IncidentStatus = "reported"     // received, pending sync
	IncidentSynced       IncidentStatus = "synced"       // synced to bureau
	IncidentAcknowledged IncidentStatus = "acknowledged" // bureau confirmed
)

// Incident is an emergency report submitted by a ranger. Fire-type reports must
// carry a geotagged photo and must be synced to the bureau within the SLA.
type Incident struct {
	ID             IncidentID     `json:"id"`
	Type           IncidentType   `json:"type"`
	TaskID         TaskID         `json:"task_id"`
	RangerID       RangerID       `json:"ranger_id"`
	Coord          Coord          `json:"coord"`
	At             time.Time      `json:"at"`
	Photo          *Photo         `json:"photo,omitempty"`
	ClientRef      string         `json:"client_ref"`
	Status         IncidentStatus `json:"status"`
	ReportedAt     time.Time      `json:"reported_at"`
	SyncedAt       time.Time      `json:"synced_at"`
	AcknowledgedAt time.Time      `json:"acknowledged_at"`
	AcknowledgedBy string         `json:"acknowledged_by"`
	SyncAttempts   int            `json:"sync_attempts"`
	Overdue        bool           `json:"overdue"`
}

// Validate enforces the reporting rules. A fire incident must carry a photo
// with a real position; all incidents require a timestamp and coordinates.
func (i Incident) Validate() error {
	if i.Type == "" {
		return errors.New("incident type is required")
	}
	if i.At.IsZero() {
		return errors.New("incident timestamp is required")
	}
	if i.Coord.Lat == 0 && i.Coord.Lng == 0 {
		return errors.New("incident coordinates are required")
	}
	if i.Type == IncidentFire {
		if i.Photo == nil {
			return errors.New("fire incident requires an attached location photo")
		}
		if i.Photo.At.IsZero() || (i.Photo.Coord.Lat == 0 && i.Photo.Coord.Lng == 0) {
			return errors.New("fire incident photo must carry location and timestamp")
		}
	}
	return nil
}

// MarkSynced records a successful bureau sync.
func (i *Incident) MarkSynced(at time.Time) {
	i.Status = IncidentSynced
	i.SyncedAt = at
}

// Acknowledge records the bureau's confirmation.
func (i *Incident) Acknowledge(by string, at time.Time) error {
	if i.Status != IncidentSynced {
		return errors.New("only a synced incident can be acknowledged")
	}
	i.Status = IncidentAcknowledged
	i.AcknowledgedBy = by
	i.AcknowledgedAt = at
	return nil
}

// RecordSyncAttempt increments the attempt counter and returns the new count.
func (i *Incident) RecordSyncAttempt() int {
	i.SyncAttempts++
	return i.SyncAttempts
}

// IsOverdue reports whether a reported incident has breached the sync SLA. The
// SLA is two minutes per the fire-reporting rule, applied to all types for
// uniform escalation.
func (i Incident) IsOverdue(now time.Time, sla time.Duration) bool {
	if i.Status != IncidentReported {
		return false
	}
	if i.ReportedAt.IsZero() {
		return false
	}
	return now.Sub(i.ReportedAt) > sla
}

// MarkOverdue flags the incident as having breached the SLA.
func (i *Incident) MarkOverdue() {
	i.Overdue = true
}

// DuplicateOf reports whether this incident duplicates another by ClientRef.
// Two incidents with the same non-empty ClientRef are the same physical report
// (possibly retransmitted after an outage) and must be merged.
func (i Incident) DuplicateOf(other Incident) bool {
	if i.ClientRef == "" || other.ClientRef == "" {
		return false
	}
	return i.ClientRef == other.ClientRef
}
