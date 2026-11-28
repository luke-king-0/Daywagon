// Package config reads process configuration from the environment.
package config

import "os"

// Config is read once at startup and passed down explicitly.
type Config struct {
	Stage     string
	TableName string
	Version   string
}

// Load reads the environment, applying defaults for local development.
func Load() Config {
	return Config{
		Stage:     getenv("STAGE", "local"),
		TableName: getenv("TABLE_NAME", ""),
		Version:   getenv("VERSION", "dev"),
	}
}

func getenv(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}
