//go:build windows

package cfapi

import (
	"fmt"
	"syscall"
	"time"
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
	procCfConnectSyncRoot    = modCldApi.NewProc("CfConnectSyncRoot")
	procCfDisconnectSyncRoot = modCldApi.NewProc("CfDisconnectSyncRoot")
	procCfCreatePlaceholders = modCldApi.NewProc("CfCreatePlaceholders")
	procCfExecute            = modCldApi.NewProc("CfExecute")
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

const connectFlagNone = 0

// Connection is an established CfConnectSyncRoot channel. The FetchData and
// FetchPlaceholders funcs are invoked by the OS on arbitrary thread-pool
// threads -- per doc.go, this is "the hard part": whether a Go func wrapped
// by syscall.NewCallback survives being called this way, under a fixed
// 60-second-per-request timeout, is unverified until cmd/cfapi-probe has run
// on a real machine. Neither func has a return value; that mirrors CF_CALLBACK
// itself (void, per cfapi.h), and syscall.NewCallback still requires a
// uintptr return in Go -- the OS ignores it, matching the C signature.
type Connection struct {
	key               connectionKey
	FetchData         func(info, params uintptr)
	FetchPlaceholders func(info, params uintptr)
}

// ConnectSyncRoot opens a bi-directional channel to a registered sync root
// and registers callbacks for CF_CALLBACK_TYPE_FETCH_DATA and
// CF_CALLBACK_TYPE_FETCH_PLACEHOLDERS. Both are registered unconditionally:
// the documentation is ambiguous about whether FETCH_PLACEHOLDERS must be in
// the table at all under a non-ALWAYS_FULL population policy, or only when a
// directory enumeration actually needs it, and a probe answering that
// distinction was not worth the extra round trip when registering a no-op is
// free.
func ConnectSyncRoot(path string, c *Connection) error {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("encode sync root path: %w", err)
	}

	fetchDataPtr := syscall.NewCallback(func(info, params uintptr) uintptr {
		if c.FetchData != nil {
			c.FetchData(info, params)
		}
		return 0
	})
	fetchPlaceholdersPtr := syscall.NewCallback(func(info, params uintptr) uintptr {
		if c.FetchPlaceholders != nil {
			c.FetchPlaceholders(info, params)
		}
		return 0
	})

	table := [3]callbackRegistration{
		{Type: callbackTypeFetchData, Callback: fetchDataPtr},
		{Type: callbackTypeFetchPlaceholders, Callback: fetchPlaceholdersPtr},
		{Type: callbackTypeNone},
	}

	hr, _, _ := procCfConnectSyncRoot.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&table[0])),
		0,
		uintptr(connectFlagNone),
		uintptr(unsafe.Pointer(&c.key)),
	)
	if hr != 0 {
		return hresultError(hr)
	}
	return nil
}

// DisconnectSyncRoot closes a channel opened by ConnectSyncRoot. Passed by
// value, not by pointer -- CF_CONNECTION_KEY is exactly 8 bytes (see
// types.go), so the Windows x64 ABI passes it in a register like any other
// 8-byte scalar rather than by hidden reference.
func DisconnectSyncRoot(c *Connection) error {
	hr, _, _ := procCfDisconnectSyncRoot.Call(uintptr(c.key))
	if hr != 0 {
		return hresultError(hr)
	}
	return nil
}

// TransferData responds to a FETCH_DATA (or VALIDATE_DATA) callback by
// delivering buf as the file's bytes at the given offset, via CfExecute with
// CF_OPERATION_TYPE_TRANSFER_DATA. info must be the raw pointer the OS
// passed as the first argument of the callback that triggered this request
// -- TransferKey and RequestKey, which CfExecute requires, are read out of
// it (see callbackInfoView in types.go) rather than tracked separately,
// since the platform hands them out fresh with every callback.
//
// Per CfExecute's documentation, Offset and Length must be 4KB-aligned
// unless the range ends at the file's logical size; callers transferring a
// file smaller than 4KB in one call (as cmd/cfapi-probe does) satisfy that
// by construction.
func (c *Connection) TransferData(info uintptr, buf []byte, offset int64) error {
	// go vet's unsafeptr check flags this uintptr->Pointer conversion --
	// correctly, in general, since a uintptr does not keep its target alive
	// for the GC. It does not apply here: info is an address the OS handed
	// this process for the duration of the callback, not a uintptr obtained
	// from (and needing to stay in sync with) a Go pointer.
	view := (*callbackInfoView)(unsafe.Pointer(info)) //nolint:govet

	opInfo := operationInfo{
		StructSize:        uint32(unsafe.Sizeof(operationInfo{})),
		Type:              operationTypeTransferData,
		ConnectionKey:     c.key,
		TransferKey:       view.TransferKey,
		CorrelationVector: view.CorrelationVector,
		RequestKey:        view.RequestKey,
	}
	params := operationParametersTransferData{
		Flags:            transferDataFlagNone,
		CompletionStatus: statusSuccess,
		Offset:           offset,
		Length:           int64(len(buf)),
	}
	params.ParamSize = uint32(unsafe.Sizeof(params))
	if len(buf) > 0 {
		params.Buffer = uintptr(unsafe.Pointer(&buf[0]))
	}

	hr, _, _ := procCfExecute.Call(
		uintptr(unsafe.Pointer(&opInfo)),
		uintptr(unsafe.Pointer(&params)),
	)
	if hr != 0 {
		return hresultError(hr)
	}
	return nil
}

// CreatePlaceholder creates one dehydrated placeholder file named name
// inside baseDir (which must already be under a connected sync root), with
// the given logical size and an opaque identity blob handed back to this
// provider's callbacks. It does not write any file content -- that happens
// later, in response to a FETCH_DATA callback.
func CreatePlaceholder(baseDir, name string, size int64, identity []byte) error {
	baseDirPtr, err := windows.UTF16PtrFromString(baseDir)
	if err != nil {
		return fmt.Errorf("encode base directory: %w", err)
	}
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return fmt.Errorf("encode placeholder name: %w", err)
	}

	now := toFileTime(time.Now())
	entry := placeholderCreateInfo{
		RelativeFileName: namePtr,
		FsMetadata: fsMetadata{
			BasicInfo: basicInfo{
				CreationTime:   now,
				LastAccessTime: now,
				LastWriteTime:  now,
				ChangeTime:     now,
			},
			FileSize: size,
		},
		Flags: placeholderCreateFlagNone,
	}
	if len(identity) > 0 {
		entry.FileIdentity = uintptr(unsafe.Pointer(&identity[0]))
		entry.FileIdentityLength = uint32(len(identity))
	}

	var entriesProcessed uint32
	hr, _, _ := procCfCreatePlaceholders.Call(
		uintptr(unsafe.Pointer(baseDirPtr)),
		uintptr(unsafe.Pointer(&entry)),
		1,
		uintptr(createFlagNone),
		uintptr(unsafe.Pointer(&entriesProcessed)),
	)
	if hr != 0 {
		return hresultError(hr)
	}
	if entry.Result != 0 {
		return fmt.Errorf("create placeholder %q: %w", name, hresultError(uintptr(uint32(entry.Result))))
	}
	return nil
}

// toFileTime converts t to a Windows FILETIME value: 100-nanosecond
// intervals since 1601-01-01, the epoch CF_FS_METADATA's timestamps use.
func toFileTime(t time.Time) int64 {
	const epochDelta = 11644473600 // seconds between 1601-01-01 and 1970-01-01
	return (t.Unix()+epochDelta)*10000000 + int64(t.Nanosecond())/100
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
