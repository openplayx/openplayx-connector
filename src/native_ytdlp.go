//go:build (linux || darwin || windows) && (amd64 || arm64)

package main

import (
	"context"
	"path/filepath"

	"github.com/openplayx/mcp-yt-dlp/src/serve"
)

func init() {
	serviceRunners["yt-dlp"] = func(ctx context.Context, directory string) error {
		return serve.Run(ctx, serve.Options{ConfigPath: filepath.Join(directory, "config.json"), SecretsPath: filepath.Join(directory, "secrets.json"), Version: version})
	}
}
