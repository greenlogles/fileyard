//go:build windows

package cfapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// CfRegisterSyncRoot registers a folder with the Cloud Files filter only.
// Explorer learns about a cloud provider from a second registration, made
// through the WinRT StorageProviderSyncRootManager, and without it shows
// every placeholder with a "not in sync" mark and none of the usual cloud
// states -- observed on real Windows as a red X on every file, where
// OpenCloud's and Nextcloud's clients show a cloud or a green tick. Both of
// those register through the WinRT API before connecting.
//
// The WinRT call is made through Windows PowerShell's projection rather than
// from Go: activating a WinRT class and awaiting its IAsyncOperation directly
// means hand-written COM vtables, while PowerShell 5.1 ships with every
// supported Windows and the folder picker already uses it. It runs once per
// mount start and is skipped when the registration is already in place.
// A changed icon or version -- every upgrade, since a release unpacks into a
// versioned folder and the icon is the exe's own -- is registered again over
// the old entry rather than unregistered first: unregistering releases the
// Cloud Filter registration too, and with it every dehydrated placeholder.
//
// Unverified: never run on real Windows. See doc.go.

const shellRegisterScript = `
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Runtime.WindowsRuntime
$null = [Windows.Storage.StorageFolder, Windows.Storage, ContentType = WindowsRuntime]
$null = [Windows.Storage.Provider.StorageProviderSyncRootManager, Windows.Storage.Provider, ContentType = WindowsRuntime]
$mgr = [Windows.Storage.Provider.StorageProviderSyncRootManager]
$id = $env:FILEYARD_SR_ID
$path = $env:FILEYARD_SR_PATH
foreach ($r in $mgr::GetCurrentSyncRoots()) {
  if ($r.Id -eq $id) {
    if ($r.Path.Path -ne $path) { $mgr::Unregister($id) }
    elseif ($r.IconResource -eq $env:FILEYARD_SR_ICON -and $r.Version -eq $env:FILEYARD_SR_VERSION) { 'already registered'; exit 0 }
  }
}
$asTask = [System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object {
  $_.Name -eq 'AsTask' -and $_.GetParameters().Count -eq 1 -and
  $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation` + "`" + `1' } | Select-Object -First 1
$task = $asTask.MakeGenericMethod([Windows.Storage.StorageFolder]).Invoke($null, @([Windows.Storage.StorageFolder]::GetFolderFromPathAsync($path)))
$null = $task.Wait(-1)
$info = New-Object Windows.Storage.Provider.StorageProviderSyncRootInfo
$info.Id = $id
$info.Path = $task.Result
$info.DisplayNameResource = $env:FILEYARD_SR_NAME
$info.IconResource = $env:FILEYARD_SR_ICON
$info.Version = $env:FILEYARD_SR_VERSION
$info.HydrationPolicy = [Windows.Storage.Provider.StorageProviderHydrationPolicy]::Full
$info.PopulationPolicy = [Windows.Storage.Provider.StorageProviderPopulationPolicy]::Full
$info.InSyncPolicy = [Windows.Storage.Provider.StorageProviderInSyncPolicy]::PreserveInsyncForSyncEngine
$info.HardlinkPolicy = [Windows.Storage.Provider.StorageProviderHardlinkPolicy]::None
$info.ShowSiblingsAsGroup = $false
if ($info.PSObject.Properties['AllowPinning']) { $info.AllowPinning = $true }
$mgr::Register($info)
'registered'
`

const shellUnregisterScript = `
$ErrorActionPreference = 'Stop'
$null = [Windows.Storage.Provider.StorageProviderSyncRootManager, Windows.Storage.Provider, ContentType = WindowsRuntime]
$mgr = [Windows.Storage.Provider.StorageProviderSyncRootManager]
foreach ($r in $mgr::GetCurrentSyncRoots()) {
  if ($r.Id -eq $env:FILEYARD_SR_ID) { $mgr::Unregister($env:FILEYARD_SR_ID); 'unregistered' }
}
`

// shellSyncRootID follows the documented provider!SID!account form. The
// account part is a hash of the folder, so two mounts never share an id and
// the same folder always gets the same one -- which is what lets a later
// unregister find it without any stored state.
func shellSyncRootID(root string) (string, error) {
	tok := windows.GetCurrentProcessToken()
	u, err := tok.GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("read the current user: %w", err)
	}
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(root))))
	return providerName + "!" + u.User.Sid.String() + "!" + hex.EncodeToString(sum[:8]), nil
}

func runShellScript(ctx context.Context, script string, env map[string]string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// -EncodedCommand, not a script on stdin: Windows PowerShell reads stdin
	// line by line and mis-parses a block that spans lines.
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-EncodedCommand", encodePowerShell(script))
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.SysProcAttr = &windows.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		return text, fmt.Errorf("%w: %s", err, text)
	}
	return text, nil
}

// encodePowerShell is the base64 of the script's UTF-16LE bytes, the form
// -EncodedCommand takes.
func encodePowerShell(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// RegisterWithShell makes Explorer treat root as this provider's sync root.
func RegisterWithShell(ctx context.Context, root, version string) (string, error) {
	id, err := shellSyncRootID(root)
	if err != nil {
		return "", err
	}
	icon, _ := os.Executable()
	return runShellScript(ctx, shellRegisterScript, map[string]string{
		"FILEYARD_SR_ID":      id,
		"FILEYARD_SR_PATH":    root,
		"FILEYARD_SR_NAME":    providerName + " - " + filepath.Base(root),
		"FILEYARD_SR_ICON":    icon + ",0",
		"FILEYARD_SR_VERSION": version,
	})
}

// UnregisterFromShell removes what RegisterWithShell added. Absent is fine.
func UnregisterFromShell(ctx context.Context, root string) error {
	id, err := shellSyncRootID(root)
	if err != nil {
		return err
	}
	_, err = runShellScript(ctx, shellUnregisterScript, map[string]string{"FILEYARD_SR_ID": id})
	return err
}
