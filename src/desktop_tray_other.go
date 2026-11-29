//go:build !windows && !linux && !darwin

package main

func runDesktopTray(store *Store) error { return nil }
