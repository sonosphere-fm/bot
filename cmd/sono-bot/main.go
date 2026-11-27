package main

import (
	"log/slog"
	"os"

	"sono-bot/internal/application"
)

func main() {
	if err := application.Run(); err != nil {
		slog.Error("bot stopped", "error", err)
		os.Exit(1)
	}
}
