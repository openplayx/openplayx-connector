//go:build !(linux && (amd64 || arm64 || arm || 386 || riscv64))

package main

import "errors"

// There is no headless qBittorrent for this system.
func enginePasswordHash(string) (string, error) { return "", errors.New("platform_unsupported") }
