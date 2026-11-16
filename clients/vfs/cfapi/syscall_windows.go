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
	procCfReportProgress     = modCldApi.NewProc("CfReportProviderProgress")
	procCfGetPlatformInfo    = modCldApi.NewProc("CfGetPlatformInfo")
	procCfUpdatePlaceholder  = modCldApi.NewProc("CfUpdatePlaceholder")
	procCfSetPinState        = modCldApi.NewProc("CfSetPinState")
	procCfGetPlaceholderInfo = modCldApi.NewProc("CfGetPlaceholderInfo")
	procCfConvertPlaceholder = modCldApi.NewProc("CfConvertToPlaceholder")
)

const (
	registerFlagNone = 0
	// registerFlagUpdate is CF_REGISTER_FLAG_UPDATE (1): update the
	// registration if the path is already a sync root instead of failing.
	// Nextcloud's registerSyncRoot() always passes this, even on what it
	// expects to be a first registration -- matched here rather than
	// registerFlagNone on the theory that an unconditional NONE could be
	// what differs between a probe run against a brand-new temp directory
	// (which has always worked) and a directory that has been registered,
	// unregistered, and re-created across repeated debugging runs.
	registerFlagUpdate = 1
)

// RegisterSyncRoot claims path as a sync root for a provider identified by
// name and version, using the policy values cross-checked against
// Nextcloud's shipping cfapiwrapper.cpp (see the constants' own comments in
// types.go for what changed and why): Hydration FULL, Population PARTIAL,
// InSync PRESERVE_INSYNC_FOR_SYNC_ENGINE, HardLink NONE, registered with
// CF_REGISTER_FLAG_UPDATE. This is the call that answers doc.go's single
// unresolved question -- whether an unpackaged .exe can register a sync root
// at all -- so its first real invocation must be on an actual Windows
// machine (see cmd/cfapi-probe) before anything is built on top of it.
func RegisterSyncRoot(path, providerName, providerVersion string) error {
	return registerSyncRoot(path, providerName, providerVersion,
		hydrationFull, populationPartial, insyncPreserveForSyncEngine, hardLinkNone, registerFlagUpdate)
}

// RegisterSyncRootWithPolicy is RegisterSyncRoot with the hydration and
// population primary policy values exposed, purely so cmd/cfapi-diag can
// sweep candidate values empirically: Microsoft's own reference pages and a
// third-party cfapi.h mirror disagree on CF_HYDRATION_POLICY_FULL's numeric
// value (2 vs 3; see types.go), and no other lead has explained
// CfCreatePlaceholders' ERROR_CLOUD_FILE_INVALID_REQUEST on this platform
// version. InSync and HardLink are fixed at RegisterSyncRoot's values; only
// the fields the original hydration/population sweep varied are exposed
// here. Not exported for any other reason -- RegisterSyncRoot is the real
// entry point.
func RegisterSyncRootWithPolicy(path, providerName, providerVersion string, hydrationPrimary, populationPrimary uint16) error {
	return registerSyncRoot(path, providerName, providerVersion,
		hydrationPrimary, populationPrimary, insyncPreserveForSyncEngine, hardLinkNone, registerFlagUpdate)
}

func registerSyncRoot(path, providerName, providerVersion string, hydrationPrimary, populationPrimary uint16, insync, hardLink uint32, registerFlag uint32) error {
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
		Hydration:  hydrationPolicy{Primary: hydrationPrimary},
		Population: populationPolicy{Primary: populationPrimary},
		InSync:     insync,
		HardLink:   hardLink,
	}

	hr, _, _ := procCfRegisterSyncRoot.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&reg)),
		uintptr(unsafe.Pointer(&pol)),
		uintptr(registerFlag),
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
	// STATUS_CLOUD_FILE_NOT_UNDER_SYNC_ROOT means a previous cleanup already
	// released this directory. Treat it as success so removal can safely retry
	// after a crash or after the client starts signed out with an old mount
	// configuration. The shell unregister that runs first also releases it.
	if hr != 0 && uint32(hr) != statusCloudFileNotUnderSyncRoot && uint32(hr) != hresultCloudFileNotUnderSyncRoot {
		return hresultError(hr)
	}
	return nil
}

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
	CancelFetchData   func(info, params uintptr)
	FetchPlaceholders func(info, params uintptr)
	CloseCompletion   func(info, params uintptr)
	DeleteCompletion  func(info, params uintptr)
	RenameCompletion  func(info, params uintptr)
}

// ConnectSyncRoot opens a bi-directional channel to a registered sync root
// and registers callbacks for CF_CALLBACK_TYPE_FETCH_DATA and
// CF_CALLBACK_TYPE_FETCH_PLACEHOLDERS, unconditionally (the documentation is
// ambiguous about whether FETCH_PLACEHOLDERS must be in the table at all
// under a non-ALWAYS_FULL population policy, or only when a directory
// enumeration actually needs it, and a probe answering that distinction was
// not worth the extra round trip when registering a no-op is free), plus the
// three NOTIFY_*_COMPLETION callbacks a Connection's own fields are wired to
// -- also unconditional, and for the same reason: all three are documented
// as "implementation ... is optional," and a Connection built with nil funcs
// (as every probe before cmd/cfapi-volume-probe's LocalChanges work did)
// still works, since the wrapper below no-ops when the field is nil. It also
// requests process details and a full path for activity logging and path
// resolution, and blocks this provider process from recursively triggering an
// implicit hydration while it inspects its own placeholders. These match the
// flags used by Nextcloud's shipping CFAPI backend.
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
	cancelFetchDataPtr := syscall.NewCallback(func(info, params uintptr) uintptr {
		if c.CancelFetchData != nil {
			c.CancelFetchData(info, params)
		}
		return 0
	})
	closeCompletionPtr := syscall.NewCallback(func(info, params uintptr) uintptr {
		if c.CloseCompletion != nil {
			c.CloseCompletion(info, params)
		}
		return 0
	})
	deleteCompletionPtr := syscall.NewCallback(func(info, params uintptr) uintptr {
		if c.DeleteCompletion != nil {
			c.DeleteCompletion(info, params)
		}
		return 0
	})
	renameCompletionPtr := syscall.NewCallback(func(info, params uintptr) uintptr {
		if c.RenameCompletion != nil {
			c.RenameCompletion(info, params)
		}
		return 0
	})

	table := [7]callbackRegistration{
		{Type: callbackTypeFetchData, Callback: fetchDataPtr},
		{Type: callbackTypeCancelFetchData, Callback: cancelFetchDataPtr},
		{Type: callbackTypeFetchPlaceholders, Callback: fetchPlaceholdersPtr},
		{Type: callbackTypeNotifyFileCloseCompletion, Callback: closeCompletionPtr},
		{Type: callbackTypeNotifyDeleteCompletion, Callback: deleteCompletionPtr},
		{Type: callbackTypeNotifyRenameCompletion, Callback: renameCompletionPtr},
		{Type: callbackTypeNone},
	}

	hr, _, _ := procCfConnectSyncRoot.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&table[0])),
		0,
		uintptr(connectFlagRequireProcessInfo|connectFlagRequireFullFilePath|connectFlagBlockSelfImplicitHydration),
		uintptr(unsafe.Pointer(&c.key)),
	)
	if hr != 0 {
		return hresultError(hr)
	}
	return nil
}

// ReportProgress refreshes Explorer's hydration progress for this transfer.
func (c *Connection) ReportProgress(info uintptr, total, completed int64) error {
	view := (*callbackInfoView)(unsafe.Pointer(info)) //nolint:govet
	hr, _, _ := procCfReportProgress.Call(
		uintptr(c.key), uintptr(view.TransferKey), uintptr(total), uintptr(completed),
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

// FailTransfer responds to a FETCH_DATA callback by reporting that this
// provider could not supply the requested range, so the platform fails the
// I/O that triggered it instead of leaving it pending until the 60-second
// callback timeout. offset and length should be the range that failed --
// CfExecute's documentation requires Length to be set to a valid value even
// on failure, though Buffer is ignored.
func (c *Connection) FailTransfer(info uintptr, offset, length int64) error {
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
		CompletionStatus: statusTransferFailed,
		Offset:           offset,
		Length:           length,
	}
	params.ParamSize = uint32(unsafe.Sizeof(params))

	hr, _, _ := procCfExecute.Call(
		uintptr(unsafe.Pointer(&opInfo)),
		uintptr(unsafe.Pointer(&params)),
	)
	if hr != 0 {
		return hresultError(hr)
	}
	return nil
}

// CompletePlaceholders answers a FETCH_PLACEHOLDERS callback with zero
// entries and CF_OPERATION_TRANSFER_PLACEHOLDERS_FLAG_DISABLE_ON_DEMAND_POPULATION,
// which both unblocks the pending 60-second request and marks the directory
// fully populated so the platform never asks again.
//
// This callback should never fire in the first place: every directory
// placeholder cfapi.go creates already carries
// CF_PLACEHOLDER_CREATE_FLAG_DISABLE_ON_DEMAND_POPULATION for the same
// reason (see its own comment in types.go), on the assumption that the
// engine always creates children proactively. This is what happens if that
// assumption is ever wrong: a clean, immediate response instead of the
// 60-second hang a nil callback (the previous state) would produce, since
// nothing would call CfExecute at all and the platform would keep waiting
// for a reply that never comes.
func (c *Connection) CompletePlaceholders(info uintptr) error {
	view := (*callbackInfoView)(unsafe.Pointer(info)) //nolint:govet

	opInfo := operationInfo{
		StructSize:        uint32(unsafe.Sizeof(operationInfo{})),
		Type:              operationTypeTransferPlaceholders,
		ConnectionKey:     c.key,
		TransferKey:       view.TransferKey,
		CorrelationVector: view.CorrelationVector,
		RequestKey:        view.RequestKey,
	}
	params := operationParametersTransferPlaceholders{
		Flags:                 transferPlaceholdersFlagDisableOnDemandPopulation,
		CompletionStatus:      statusSuccess,
		PlaceholderTotalCount: 0,
		PlaceholderCount:      0,
	}
	params.ParamSize = uint32(unsafe.Sizeof(params))

	hr, _, _ := procCfExecute.Call(
		uintptr(unsafe.Pointer(&opInfo)),
		uintptr(unsafe.Pointer(&params)),
	)
	if hr != 0 {
		return hresultError(hr)
	}
	return nil
}

// PlaceholderOptions describes the placeholder CreatePlaceholder creates.
type PlaceholderOptions struct {
	Size     int64
	ModTime  time.Time
	IsDir    bool
	Identity []byte
	// Supersede overwrites an existing placeholder's metadata via
	// CF_PLACEHOLDER_CREATE_FLAG_SUPERSEDE, rather than failing because one
	// is already there. Used for UpdatePlaceholder.
	Supersede bool
	// FileAttributes is passed through to FILE_BASIC_INFO.FileAttributes.
	// Zero (the default used everywhere in this package so far) has always
	// worked in every probe run prior to 2026-08-18; included as an
	// explicit, settable field purely so cmd/cfapi-diag can test whether a
	// nonzero value (e.g. FILE_ATTRIBUTE_NORMAL, 0x80) changes anything now
	// that it does not.
	FileAttributes uint32
}

// CreatePlaceholder creates one placeholder file or directory named name
// inside baseDir (which must already be under a connected sync root). For a
// file this does not write any content -- that happens later, in response
// to a FETCH_DATA callback. A directory is created with
// CF_PLACEHOLDER_CREATE_FLAG_DISABLE_ON_DEMAND_POPULATION always set; see
// that flag's own comment in types.go for why that is sound here.
func CreatePlaceholder(baseDir, name string, opts PlaceholderOptions) error {
	baseDirPtr, err := windows.UTF16PtrFromString(baseDir)
	if err != nil {
		return fmt.Errorf("encode base directory: %w", err)
	}
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return fmt.Errorf("encode placeholder name: %w", err)
	}

	entry := placeholderCreateInfo{
		RelativeFileName: namePtr,
		FsMetadata:       buildFsMetadata(opts.Size, opts.ModTime, opts.IsDir, opts.FileAttributes),
		Flags:            placeholderCreateFlagMarkInSync,
	}
	if opts.IsDir {
		entry.Flags |= placeholderCreateFlagDisableOnDemandPopulation
	}
	if opts.Supersede {
		entry.Flags |= placeholderCreateFlagSupersede
	}
	if len(opts.Identity) > 0 {
		entry.FileIdentity = uintptr(unsafe.Pointer(&opts.Identity[0]))
		entry.FileIdentityLength = uint32(len(opts.Identity))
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

// buildFsMetadata assembles the CF_FS_METADATA both CreatePlaceholder and
// UpdatePlaceholder send, so the two never drift on how a size/modTime/isDir
// triple becomes FILETIME fields plus attributes.
//
// isDir sets FILE_ATTRIBUTE_DIRECTORY unconditionally, on top of whatever
// attrs the caller passed -- NTFS decides file-vs-directory from this flag,
// the same as any CreateFile-family call, not from
// CF_PLACEHOLDER_CREATE_FLAG_DISABLE_ON_DEMAND_POPULATION or a zero size.
// Without it, a directory placeholder is created but not recognized as a
// directory, and a later CfCreatePlaceholders call that names it as
// BaseDirectoryPath fails with ERROR_DIRECTORY (HRESULT 0x8007010B, "The
// directory name is invalid") -- confirmed on real Windows creating a
// second-level folder (ensureParents's "Camera" placeholder, then a
// CreatePlaceholder for "Camera/2026" naming it as BaseDirectoryPath).
// Nextcloud's cfapiwrapper.cpp sets this same flag explicitly for the same
// reason.
func buildFsMetadata(size int64, modTime time.Time, isDir bool, attrs uint32) fsMetadata {
	mtime := modTime
	if mtime.IsZero() {
		mtime = time.Now()
	}
	ft := toFileTime(mtime)
	if isDir {
		size = 0
		attrs |= windows.FILE_ATTRIBUTE_DIRECTORY
	}
	return fsMetadata{
		BasicInfo: basicInfo{
			CreationTime:   ft,
			LastAccessTime: ft,
			LastWriteTime:  ft,
			ChangeTime:     ft,
			FileAttributes: attrs,
		},
		FileSize: size,
	}
}

// PlaceholderMetadata is the subset of CF_FS_METADATA UpdatePlaceholder
// applies. Passed as a pointer, never a value, because a caller with nothing
// to change must be able to omit it entirely -- see UpdatePlaceholder's own
// comment on why a zeroed CF_FS_METADATA is not a safe stand-in for that.
type PlaceholderMetadata struct {
	Size           int64
	ModTime        time.Time
	IsDir          bool
	FileAttributes uint32
}

// UpdatePlaceholder calls CfUpdatePlaceholder against an already-open handle.
//
// meta is applied only when non-nil. CfUpdatePlaceholder's own documentation
// is explicit that there is no sentinel for "leave this field alone" within
// CF_FS_METADATA itself -- "there is no special value in FileSize; a 0 value
// truncates the file size to 0" -- so the only safe way to change nothing is
// to omit the whole struct, which passing a nil *CF_FS_METADATA to the API
// does.
//
// identity is optional; when empty, the placeholder's existing FileIdentity
// is left as-is (CF_UPDATE_FLAG_REMOVE_FILE_IDENTITY, which would clear it,
// is never set here).
func UpdatePlaceholder(h windows.Handle, meta *PlaceholderMetadata, identity []byte, flags uint32) error {
	var fsMetaPtr uintptr
	if meta != nil {
		fm := buildFsMetadata(meta.Size, meta.ModTime, meta.IsDir, meta.FileAttributes)
		fsMetaPtr = uintptr(unsafe.Pointer(&fm))
	}
	var identityPtr uintptr
	var identityLen uint32
	if len(identity) > 0 {
		identityPtr = uintptr(unsafe.Pointer(&identity[0]))
		identityLen = uint32(len(identity))
	}

	var usn int64
	hr, _, _ := procCfUpdatePlaceholder.Call(
		uintptr(h),
		fsMetaPtr,
		identityPtr,
		uintptr(identityLen),
		0, // DehydrateRangeArray -- unused; updateFlagDehydrate invalidates the
		0, // whole file and silently drops this pair, per its own documentation.
		uintptr(flags),
		uintptr(unsafe.Pointer(&usn)),
		0, // Overlapped -- always synchronous; see the function's own doc comment.
	)
	if hr != 0 {
		return hresultError(hr)
	}
	return nil
}

// convertFlagMarkInSync is CF_CONVERT_FLAG_MARK_IN_SYNC (0x1). Without it a
// converted item shows as not in sync in Explorer's status column.
const convertFlagMarkInSync uint32 = 0x1

// ConvertToPlaceholder turns an ordinary file or directory already inside the
// sync root -- one the user created -- into a placeholder, keeping its
// content. Without this, a file or folder made locally stays an ordinary
// NTFS item that Explorer marks as not belonging to the provider. A
// directory converted without CF_CONVERT_FLAG_ENABLE_ON_DEMAND_POPULATION is
// treated as fully populated, matching every directory placeholder this
// package creates.
//
// Unverified: never run on real Windows. See doc.go.
func ConvertToPlaceholder(native string, identity []byte) error {
	h, err := openPlaceholderHandle(native, windows.GENERIC_READ|windows.GENERIC_WRITE, false)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer windows.CloseHandle(h)
	var identityPtr uintptr
	if len(identity) > 0 {
		identityPtr = uintptr(unsafe.Pointer(&identity[0]))
	}
	var usn int64
	hr, _, _ := procCfConvertPlaceholder.Call(
		uintptr(h),
		identityPtr,
		uintptr(len(identity)),
		uintptr(convertFlagMarkInSync),
		uintptr(unsafe.Pointer(&usn)),
		0, // Overlapped -- synchronous
	)
	if hr != 0 {
		return hresultError(hr)
	}
	return nil
}

// isPlaceholder reports whether native is a Cloud Files placeholder. Every
// placeholder is a reparse point; an ordinary file the user created is not.
func isPlaceholder(native string) bool {
	p, err := windows.UTF16PtrFromString(native)
	if err != nil {
		return false
	}
	attrs, err := windows.GetFileAttributes(p)
	return err == nil && attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// SetPinState calls CfSetPinState against an already-open handle.
func SetPinState(h windows.Handle, state, flags uint32) error {
	hr, _, _ := procCfSetPinState.Call(uintptr(h), uintptr(state), uintptr(flags), 0)
	if hr != 0 {
		return hresultError(hr)
	}
	return nil
}

// PlaceholderPinState reads a placeholder's CF_PIN_STATE via
// CfGetPlaceholderInfo(CF_PLACEHOLDER_INFO_BASIC).
//
// The buffer holds the fixed header only, never the trailing FileIdentity.
// The API fills what fits and fails with HRESULT_FROM_WIN32(ERROR_MORE_DATA)
// when the identity does not, so that error with the header fully returned is
// a success here.
func PlaceholderPinState(h windows.Handle) (uint32, error) {
	var info placeholderBasicInfo
	var returned uint32
	hr, _, _ := procCfGetPlaceholderInfo.Call(
		uintptr(h),
		uintptr(placeholderInfoBasic),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&returned)),
	)
	if hr != 0 && !(uint32(hr) == 0x80070000|uint32(windows.ERROR_MORE_DATA) && uintptr(returned) >= unsafe.Offsetof(info.FileIdentityLength)) {
		return 0, hresultError(hr)
	}
	return info.PinState, nil
}

// openPlaceholderHandle opens native for UpdatePlaceholder or SetPinState.
//
// exclusive requests a share-nothing handle, which CF_UPDATE_FLAG_DEHYDRATE's
// own documentation requires ("the caller must acquire an exclusive handle
// ... or data corruption can occur", recommending CfOpenFileWithOplock,
// which this package does not bind). A share-nothing CreateFile is the
// documented fallback -- "the platform does not validate the exclusiveness
// of the handle" -- at the cost of failing loudly with a sharing violation,
// rather than risking corruption, when another application already has the
// file open. That failure is treated as a plain, retryable error by every
// caller here, never escalated.
//
// FILE_FLAG_BACKUP_SEMANTICS is set unconditionally: it is required to open
// a directory handle at all, and is harmless on a file, which is simpler
// than a caller having to know in advance which one native is.
func openPlaceholderHandle(native string, access uint32, exclusive bool) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(native)
	if err != nil {
		return 0, fmt.Errorf("encode path: %w", err)
	}
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	if exclusive {
		share = 0
	}
	h, err := windows.CreateFile(p, access, share, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, err
	}
	return h, nil
}

// NormalizedPathForRoot returns path in CF_CALLBACK_INFO.NormalizedPath's
// device namespace. CF_CALLBACK_INFO does not return a drive-letter or a
// volume-relative path; it returns a fully resolved path such as
// \Device\HarddiskVolume3\Users\alex\FileYard. GetFinalPathNameByHandle with
// VOLUME_NAME_NT is the matching namespace, and obtaining it from the actual
// root handle also handles a root beneath a volume mount point correctly.
func NormalizedPathForRoot(path string) (string, error) {
	h, err := openPlaceholderHandle(path, windows.FILE_READ_ATTRIBUTES, false)
	if err != nil {
		return "", fmt.Errorf("open sync root: %w", err)
	}
	defer windows.CloseHandle(h)

	// VOLUME_NAME_NT. FILE_NAME_NORMALIZED is zero, so it does not need an
	// additional flag bit here.
	const volumeNameNT = 0x2
	for size := uint32(512); size <= 32768; size *= 2 {
		buf := make([]uint16, size)
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], size, volumeNameNT)
		if err != nil {
			return "", fmt.Errorf("get final sync-root path: %w", err)
		}
		if n < size {
			return windows.UTF16ToString(buf[:n]), nil
		}
	}
	return "", fmt.Errorf("get final sync-root path: path exceeds %d UTF-16 characters", 32768)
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

// NormalizedPath decodes the absolute path Windows associates with the
// callback that produced info -- the item's current path on disk, kept live
// by NTFS itself rather than by anything this package tracks. That is a
// deliberate choice over an identity blob: a blob this package set at
// creation time goes stale the instant the file is renamed outside a call
// this package makes, and nothing here would notice; NormalizedPath cannot
// go stale, because the platform recomputes it on every callback.
func NormalizedPath(info uintptr) string {
	view := (*callbackInfoView)(unsafe.Pointer(info)) //nolint:govet
	if view.NormalizedPath == nil {
		return ""
	}
	return windows.UTF16PtrToString(view.NormalizedPath)
}

// CallbackFileSize is the logical placeholder size supplied with a callback.
func CallbackFileSize(info uintptr) int64 {
	return (*callbackInfoView)(unsafe.Pointer(info)).FileSize //nolint:govet
}

// TransferID identifies all callbacks belonging to one hydration request.
func TransferID(info uintptr) int64 {
	return int64((*callbackInfoView)(unsafe.Pointer(info)).TransferKey) //nolint:govet
}

// CallbackProcess returns the process details Windows attached to a callback.
// The strings are diagnostic only; paths and transfer keys remain the source
// of truth for serving the request.
func CallbackProcess(info uintptr) (id uint32, image, application string) {
	view := (*callbackInfoView)(unsafe.Pointer(info)) //nolint:govet
	if view.ProcessInfo == 0 {
		return 0, "", ""
	}
	process := (*callbackProcessInfoView)(unsafe.Pointer(view.ProcessInfo)) //nolint:govet
	if process.ImagePath != nil {
		image = windows.UTF16PtrToString(process.ImagePath)
	}
	if process.ApplicationID != nil {
		application = windows.UTF16PtrToString(process.ApplicationID)
	}
	return process.ProcessID, image, application
}

// FetchDataRange decodes the byte range a FETCH_DATA callback is asking for
// from params, the callback's second argument. RequiredLength of -1
// (documented as CF_EOF) means "to the end of the file" and is returned
// unchanged; callers resolve that against the item's known size.
func FetchDataRange(params uintptr) (offset, length int64) {
	p := (*callbackParametersFetchData)(unsafe.Pointer(params)) //nolint:govet
	return p.RequiredFileOffset, p.RequiredLength
}

// CloseCompletionDeleted reports whether a NOTIFY_FILE_CLOSE_COMPLETION
// callback's params carry CF_CALLBACK_CLOSE_COMPLETION_FLAG_DELETED --
// "the placeholder is deleted as a result of the close" -- which
// handleCloseCompletion uses to defer to the DELETE_COMPLETION handler
// instead of reporting a stat it would fail to take anyway.
func CloseCompletionDeleted(params uintptr) bool {
	p := (*callbackParametersCloseCompletion)(unsafe.Pointer(params)) //nolint:govet
	return p.Flags&closeCompletionFlagDeleted != 0
}

// RenameCompletionSourcePath decodes the pre-rename path (relative to the
// volume, backslash-separated -- the same shape NormalizedPath returns) from
// a NOTIFY_RENAME_COMPLETION callback's params. NormalizedPath(info) gives
// the *new* path for this same callback; the two together are what let
// handleRenameCompletion build a vfs.LocalChange with both Path and OldPath.
func RenameCompletionSourcePath(params uintptr) string {
	p := (*callbackParametersRenameCompletion)(unsafe.Pointer(params)) //nolint:govet
	if p.SourcePath == nil {
		return ""
	}
	return windows.UTF16PtrToString(p.SourcePath)
}

// PlatformInfo reports the cloud files platform's build, revision, and
// integration numbers. Diagnostic: see platformInfo's doc comment in
// types.go for why this matters right now.
func PlatformInfo() (build, revision, integration uint32, err error) {
	var info platformInfo
	hr, _, _ := procCfGetPlatformInfo.Call(uintptr(unsafe.Pointer(&info)))
	if hr != 0 {
		return 0, 0, 0, hresultError(hr)
	}
	return info.BuildNumber, info.RevisionNumber, info.IntegrationNumber, nil
}
