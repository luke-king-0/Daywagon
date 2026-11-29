package config

import "testing"

func TestLoadDefaults(t *testing.T) {
	t.Setenv("STAGE", "")
	t.Setenv("TABLE_NAME", "")
	t.Setenv("VERSION", "")
	t.Setenv("MAP_KEY_NAME", "")
	t.Setenv("AWS_REGION", "")

	got := Load()
	want := Config{Stage: "local", TableName: "", Version: "dev"}
	if got != want {
		t.Fatalf("Load() = %+v, want %+v", got, want)
	}
}

func TestLoadFromEnv(t *testing.T) {
	t.Setenv("STAGE", "dev")
	t.Setenv("TABLE_NAME", "rb-dev")
	t.Setenv("VERSION", "abc123")
	t.Setenv("MAP_KEY_NAME", "rb-dev-map")
	t.Setenv("AWS_REGION", "us-east-1")

	got := Load()
	want := Config{Stage: "dev", TableName: "rb-dev", Version: "abc123", MapKeyName: "rb-dev-map", Region: "us-east-1"}
	if got != want {
		t.Fatalf("Load() = %+v, want %+v", got, want)
	}
}
