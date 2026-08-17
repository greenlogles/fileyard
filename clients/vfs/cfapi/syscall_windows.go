//go:build windows

package cfapi

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// modCldApi is loaded lazily -- the DLL is part of every supported Windows
// version (10 1709+), so this never fails at Start-time on a machine that
// can run the rest of the client, and loading it eagerly at package init
// would break every other platform's build if this file were ever imported
// unconditionally.
var (
	modCldApi                = windows.NewLazySystemDLL("CldApi.dll")
	procCfRegisterSyncRoot   = modCldApi.NewProc("CfRegisterSyncRoot")
	procCfUnregisterSyncRoot = modCldApi.NewProc("CfUnregisterSyncRoot")
)

const registerFlagNone = 0

// RegisterSyncRoot claims path as a sync root for a provider identified by
// name and version. This is the call that answers doc.go's single
// unresolved question -- whether an unpackaged .exe can register a sync root
// at all -- so its first real invocation must be on an actual Windows
// machine (see cmd/cfapi-probe) before anything is built on top of it.
func RegisterSyncRoot(path, providerName, providerVersion string) error {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("encode sync root path: %w", err)
	}
	namePtr, err := windows.UTF16PtrFromString(providerName)
	if err != nil {
		return fmt.Errorf("encode provider name: %w", err)
	}
	versionPtr, err := windows.UTF16PtrFromString(providerVersion)
	if err != nil {
		return fmt.Errorf("encode provider version: %w", err)
	}

	reg := syncRegistration{
		StructSize:      uint32(unsafe.Sizeof(syncRegistration{})),
		ProviderName:    namePtr,
		ProviderVersion: versionPtr,
	}
	pol := syncPolicies{
		StructSize: uint32(unsafe.Sizeof(syncPolicies{})),
		Hydration:  hydrationPolicy{Primary: hydrationFull},
		Population: populationPolicy{Primary: populationFull},
	}

	hr, _, _ := procCfRegisterSyncRoot.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&reg)),
		uintptr(unsafe.Pointer(&pol)),
		uintptr(registerFlagNone),
	)
	if hr != 0 {
		return hresultError(hr)
	}
	return nil
}

// UnregisterSyncRoot releases a sync root registered by RegisterSyncRoot.
func UnregisterSyncRoot(path string) error {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("encode sync root path: %w", err)
	}
	hr, _, _ := procCfUnregisterSyncRoot.Call(uintptr(unsafe.Pointer(pathPtr)))
	if hr != 0 {
		return hresultError(hr)
	}
	return nil
}

// hresultError decodes an HRESULT returned directly by a CldApi call (there
// is no separate GetLastError step here). Most CldApi failures are a Win32
// error code wrapped via HRESULT_FROM_WIN32 -- the top 16 bits read
// 0x8007 -- so unwrapping to syscall.Errno gets the real FormatMessage text
// instead of a bare hex code.
func hresultError(hr uintptr) error {
	h := uint32(hr)
	if h&0xFFFF0000 == 0x80070000 {
		return fmt.Errorf("HRESULT 0x%08X: %w", h, syscall.Errno(h&0xFFFF))
	}
	return fmt.Errorf("HRESULT 0x%08X", h)
}
