package domain

import "time"

// RecoveryEventType classifies a recovery action taken by the system.
type RecoveryEventType string

const (
	RecoveryDeviceLost RecoveryEventType = "device_lost" // 设备失联
	RecoveryTakeover   RecoveryEventType = "takeover"    // 邻近组接管
	RecoveryNoTakeover RecoveryEventType = "no_takeover" // 无可用接管组
)

// RecoveryEvent records an autonomous recovery action, e.g. backtracking a
// trajectory and assigning a neighbouring group when a terminal goes dark.
type RecoveryEvent struct {
	ID             string            `json:"id"`
	Type           RecoveryEventType `json:"type"`
	TaskID         TaskID            `json:"task_id"`
	TakeoverTaskID TaskID            `json:"takeover_task_id,omitempty"`
	LastCoord      Coord             `json:"last_coord"`
	LastSeenAt     time.Time         `json:"last_seen_at"`
	Segments       int               `json:"segments"`
	Reason         string            `json:"reason"`
	ChiefStationID StationID         `json:"chief_station_id"`
	CreatedAt      time.Time         `json:"created_at"`
}

// ChiefNotification is a review request raised for the station chief, e.g. to
// 复核 an interrupted patrol.
type ChiefNotification struct {
	ID        string    `json:"id"`
	TaskID    TaskID    `json:"task_id"`
	StationID StationID `json:"station_id"`
	Reason    string    `json:"reason"`
	Read      bool      `json:"read"`
	CreatedAt time.Time `json:"created_at"`
}
