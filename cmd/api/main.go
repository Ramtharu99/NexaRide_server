package main

import (
	"context"
	"log/slog"
	"os"

	"nexaride-backend/config"
	"nexaride-backend/internal/app"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	a, err := app.New(context.Background(), cfg)
	if err != nil {
		slog.Error("failed to start", "error", err)
		os.Exit(1)
	}
	if err := a.Run(); err != nil {
		slog.Error("server error", "error", err)
		os.Exit(1)
	}
}
