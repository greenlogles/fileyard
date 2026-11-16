//go:build windows

package main

import (
	"os/exec"

	"golang.org/x/sys/windows"
)

// noConsole keeps a console program started from this GUI executable --
// PowerShell for the folder picker -- from flashing a console window. Only
// the console is suppressed: a window the program opens itself still shows.
func noConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &windows.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}
