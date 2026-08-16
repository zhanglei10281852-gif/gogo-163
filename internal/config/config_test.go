package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoad_ParsesStringDurations(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	content := `{
		"http_addr": ":49008",
		"heartbeat_stale_after": "5m",
		"sync_interval": "30s",
		"recovery_interval": "1m",
		"incident_sync_sla": "2m",
		"check_in_max_interval": "15m",
		"route_deviation_meters": 50
	}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.HeartbeatStaleAfter.D() != 5*time.Minute {
		t.Fatalf("heartbeat=%v want 5m", cfg.HeartbeatStaleAfter.D())
	}
	if cfg.IncidentSyncSLA.D() != 2*time.Minute {
		t.Fatalf("sla=%v want 2m", cfg.IncidentSyncSLA.D())
	}
	if cfg.RouteDeviationMeters != 50 {
		t.Fatalf("deviation=%v want 50", cfg.RouteDeviationMeters)
	}
}

func TestLoad_MissingFileUsesDefaults(t *testing.T) {
	cfg, err := Load("/nonexistent/path/config.json")
	if err != nil {
		t.Fatalf("missing file should not error: %v", err)
	}
	if cfg.HTTPAddr != ":49008" {
		t.Fatalf("default addr=%q want :49008", cfg.HTTPAddr)
	}
	if cfg.CheckInMaxInterval.D() != 15*time.Minute {
		t.Fatalf("default interval=%v want 15m", cfg.CheckInMaxInterval.D())
	}
}

func TestLoad_EnvOverridesAddr(t *testing.T) {
	t.Setenv("ECOPATROL_HTTP_ADDR", ":7777")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.HTTPAddr != ":7777" {
		t.Fatalf("addr=%q want :7777", cfg.HTTPAddr)
	}
}

func TestLoad_InvalidDurationErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"sync_interval":"not-a-duration"}`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("invalid duration must error")
	}
}
