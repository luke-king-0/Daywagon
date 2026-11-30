package main

import (
	"io"
	"log/slog"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
)

func newLogger(w io.Writer, cfg config.Config) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, nil)).With("service", "readyborrow-api", "stage", cfg.Stage, "version", cfg.Version)
}

func initLoggingAndConfig(w io.Writer) config.Config {
	slog.SetDefault(newLogger(w, config.Deployment()))
	return config.Load()
}
