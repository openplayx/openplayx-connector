//go:build linux && (amd64 || arm64 || arm || 386 || riscv64)

package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/openplayx/bittorrent-server/src/serve"
)

func enginePasswordHash(password string) (string, error) { return serve.EnginePasswordHash(password) }

func init() {
	serviceRunners["qbittorrent"] = func(ctx context.Context, directory string) error {
		return serve.Run(ctx, filepath.Join(directory, "config.json"), version, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	}
}
