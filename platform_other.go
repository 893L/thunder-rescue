//go:build !windows

package main

import "fmt"

func platformStopThunder(cfg *Config) error {
	return fmt.Errorf("thunder stop only supported on Windows")
}
func platformStartThunder(cfg *Config) error {
	return fmt.Errorf("thunder start only supported on Windows")
}
func shellOpen(path string) error { return fmt.Errorf("ShellExecute only supported on Windows") }
func uiImportTorrent(torrentPath string) (bool, string) {
	return false, "ui import only supported on Windows"
}
