package config

import "testing"

func TestLoadDefaults(t *testing.T) {
	t.Setenv("STAGE", "")
	t.Setenv("TABLE_NAME", "")
	t.Setenv("VERSION", "")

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

	got := Load()
	want := Config{Stage: "dev", TableName: "rb-dev", Version: "abc123"}
	if got != want {
		t.Fatalf("Load() = %+v, want %+v", got, want)
	}
}
