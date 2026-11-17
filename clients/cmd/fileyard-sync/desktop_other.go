//go:build !(linux && cgo)

package main

import "log/slog"

// Desktop entries and folder icons are a Linux desktop matter; Windows
// registers its icons through the executable's resources and the sync root
// (shellreg_windows.go), and a cgo-free Linux build is headless.

func installDesktopIntegration(*slog.Logger) {}
func markFolder(string, *slog.Logger)        {}
func unmarkFolder(string, *slog.Logger)      {}
