//go:build !windows

package main

func restoreWindow(dataDir string)                     {}
func trackWindow(dataDir string, stop <-chan struct{}) { <-stop }
func saveWindowNow(dataDir string)                     {}
