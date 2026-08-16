// Package config loads runtime configuration for the ecopatrol service.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Duration is a time.Duration that unmarshals from JSON either as a number of
// nanoseconds or as a duration string such as "5m" / "30s". This lets the
// config file use human-readable durations while the rest of the code works
// with plain time.Duration values.
type Duration time.Duration

// UnmarshalJSON accepts a JSON number (nanoseconds) or a quoted duration string.
func (d *Duration) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*d = 0
		return nil
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		*d = Duration(v)
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	*d = Duration(v)
	return nil
}

// D returns the value as a standard time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// Config holds all tunables for the service. Sensible production defaults are
// applied when a field is unset so the binary can run without a config file.
type Config struct {
	HTTPAddr             string   `json:"http_addr"`
	HeartbeatStaleAfter  Duration `json:"heartbeat_stale_after"`
	SyncInterval         Duration `json:"sync_interval"`
	RecoveryInterval     Duration `json:"recovery_interval"`
	IncidentSyncSLA      Duration `json:"incident_sync_sla"`
	CheckInMaxInterval   Duration `json:"check_in_max_interval"`
	RouteDeviationMeters float64  `json:"route_deviation_meters"`
}

// Defaults returns production-oriented defaults. They can be overridden by a
// config file or environment variables.
func Defaults() Config {
	return Config{
		HTTPAddr:             ":49008",
		HeartbeatStaleAfter:  Duration(5 * time.Minute),
		SyncInterval:         Duration(30 * time.Second),
		RecoveryInterval:     Duration(time.Minute),
		IncidentSyncSLA:      Duration(2 * time.Minute),
		CheckInMaxInterval:   Duration(15 * time.Minute),
		RouteDeviationMeters: 50,
	}
}

// Load reads the JSON config file at path (if non-empty) and applies an
// environment variable override for HTTP_ADDR. Missing files are not an error:
// the defaults are returned instead so the service is self-contained.
func Load(path string) (Config, error) {
	cfg := Defaults()
	if path != "" {
		data, err := os.ReadFile(path)
		if err == nil {
			if err := json.Unmarshal(data, &cfg); err != nil {
				return Config{}, fmt.Errorf("parse config %s: %w", path, err)
			}
		} else if !os.IsNotExist(err) {
			return Config{}, fmt.Errorf("read config %s: %w", path, err)
		}
	}
	if v := os.Getenv("ECOPATROL_HTTP_ADDR"); v != "" {
		cfg.HTTPAddr = v
	}
	if cfg.HTTPAddr == "" {
		cfg.HTTPAddr = ":49008"
	}
	return cfg, nil
}
