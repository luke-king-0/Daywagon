package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
)

func TestLoggerEmitsDeploymentFields(t *testing.T) {
	var buf bytes.Buffer
	newLogger(&buf, config.Config{Stage: "dev", Version: "test-build"}).Info("starting", "event", "startup.test")
	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{
		"service": "readyborrow-api", "stage": "dev", "version": "test-build", "event": "startup.test", "level": "INFO",
	} {
		if record[field] != want {
			t.Errorf("%s = %v, want %q", field, record[field], want)
		}
	}
}

func TestInitLoggingAndConfigLogsInvalidHubCoordAsJSON(t *testing.T) {
	t.Setenv("STAGE", "dev")
	t.Setenv("VERSION", "test-build")
	t.Setenv("HUB_LAT", "bad-lat-value")
	t.Setenv("HUB_LNG", "-84.218")

	var buf bytes.Buffer
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })

	_ = initLoggingAndConfig(&buf)
	if strings.Contains(buf.String(), "bad-lat-value") {
		t.Fatalf("log leaks env value: %s", buf.String())
	}

	var records []map[string]any
	dec := json.NewDecoder(&buf)
	for {
		var record map[string]any
		if err := dec.Decode(&record); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("decode log: %v", err)
		}
		records = append(records, record)
	}
	if len(records) != 1 {
		t.Fatalf("records = %v, want 1", records)
	}
	for field, want := range map[string]string{
		"service": "readyborrow-api",
		"stage":   "dev",
		"version": "test-build",
		"event":   "startup.invalid_hub_coord",
		"level":   "WARN",
		"var":     "HUB_LAT",
	} {
		if records[0][field] != want {
			t.Errorf("%s = %v, want %q", field, records[0][field], want)
		}
	}
}
