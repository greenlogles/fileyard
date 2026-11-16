package cfapi

// Struct layouts for the cfapi.h types this package binds to, kept apart
// from syscall_windows.go so their offsets can be checked in types_test.go
// without importing golang.org/x/sys/windows -- that package only builds
// under GOOS=windows, but these are amd64 ABI facts, not OS facts, so the
// layout can and must be verified without a Windows machine.
//
// Field order and types are taken from the Microsoft Learn reference pages
// for CF_SYNC_REGISTRATION, CF_SYNC_POLICIES, CF_HYDRATION_POLICY,
// CF_POPULATION_POLICY and CF_INSYNC_POLICY (fetched 2026-08-17).
// CF_HARDLINK_POLICY and CF_PLACEHOLDER_MANAGEMENT_POLICY were not fetched
// individually -- their *_NONE / *_DEFAULT members are assumed to be 0,
// consistent with every other enum in this family (CF_INSYNC_POLICY_NONE is
// confirmed 0), and both fields are left zeroed for that reason. Confirm this
// assumption does not produce ERROR_INVALID_PARAMETER on the first real run.

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

// hydrationPolicy mirrors CF_HYDRATION_POLICY: a primary policy plus a
// bitmask of modifiers, each a USHORT.
type hydrationPolicy struct {
	Primary  uint16
	Modifier uint16
}

// populationPolicy mirrors CF_POPULATION_POLICY.
type populationPolicy struct {
	Primary  uint16
	Modifier uint16
}

const (
	// statusCloudFileNotUnderSyncRoot is
	// STATUS_CLOUD_FILE_NOT_UNDER_SYNC_ROOT (0xC000CF13), returned by
	// CfUnregisterSyncRoot when the path has already been unregistered.
	statusCloudFileNotUnderSyncRoot uint32 = 0xC000CF13

	// hresultCloudFileNotUnderSyncRoot is the same condition as
	// HRESULT_FROM_WIN32(ERROR_CLOUD_FILE_NOT_UNDER_SYNC_ROOT). Observed on
	// real Windows at sign-out: StorageProviderSyncRootManager.Unregister
	// releases the Cloud Filter registration too, so the CfUnregisterSyncRoot
	// that follows it finds nothing and reports it in this form.
	hresultCloudFileNotUnderSyncRoot uint32 = 0x80070186

	// connectFlagRequireFullFilePath is
	// CF_CONNECT_FLAG_REQUIRE_FULL_FILE_PATH (0x4). Without it the platform
	// does not promise to include the device-qualified full path in
	// CF_CALLBACK_INFO.NormalizedPath. The volume resolves a callback back to
	// its mount-relative server path from that field, so connecting without
	// this flag makes ordinary opens (including Explorer copies) unable to
	// find their remote source.
	connectFlagRequireFullFilePath uint32 = 0x4
	// connectFlagRequireProcessInfo asks the platform to populate
	// CF_CALLBACK_INFO.ProcessInfo. Nextcloud requests it so its hydration log
	// identifies the application that opened a placeholder and so it can avoid
	// a provider-triggered implicit hydration deadlock.
	connectFlagRequireProcessInfo uint32 = 0x2
	// connectFlagBlockSelfImplicitHydration makes the platform reject implicit
	// hydration caused by this provider process. A sync engine inspecting one
	// of its own placeholders must not recursively wait on its own callback.
	connectFlagBlockSelfImplicitHydration uint32 = 0x8

	// hydrationFull is CF_HYDRATION_POLICY_FULL (2): a dehydrated
	// placeholder is fully fetched before any read completes. Simpler
	// than PROGRESSIVE (1) for a first cut -- no random-seek fetches to
	// handle -- and unlike PARTIAL (0) it is documented as supported.
	hydrationFull uint16 = 2

	// populationFull is CF_POPULATION_POLICY_FULL (2): the platform asks
	// for a whole directory's entries on first access, matching doc.go's
	// single FETCH_PLACEHOLDERS callback. PARTIAL (0) is documented as
	// "not currently supported by the platform," but Nextcloud's shipping
	// cfapiwrapper.cpp registers with PARTIAL and works -- moot for either
	// implementation in practice, since both set
	// CF_PLACEHOLDER_CREATE_FLAG_DISABLE_ON_DEMAND_POPULATION on every
	// directory, which means the platform never actually asks. Kept as
	// FULL here because it matches the documentation; populationPartial
	// exists so cmd/cfapi-diag can register a root that matches
	// Nextcloud's exactly, in case the "not currently supported" note is
	// stale.
	populationFull    uint16 = 2
	populationPartial uint16 = 0

	// insyncPreserveForSyncEngine is
	// CF_INSYNC_POLICY_PRESERVE_INSYNC_FOR_SYNC_ENGINE (0x80000000).
	// CF_SYNC_POLICIES.InSync was left at its zero value
	// (CF_INSYNC_POLICY_NONE) everywhere in this package until this was
	// found: Nextcloud's registerSyncRoot() sets this value explicitly,
	// and it is a registration-time field never varied by the
	// hydration/population sweep in cmd/cfapi-diag, so it was never ruled
	// out as the cause of CfCreatePlaceholders' ERROR_CLOUD_FILE_INVALID_REQUEST.
	insyncPreserveForSyncEngine uint32 = 0x80000000

	// hardLinkNone is CF_HARDLINK_POLICY_NONE (0) -- what this package
	// already registers with by leaving the field zeroed, confirmed
	// against Nextcloud's own explicit policies.HardLink = CF_HARDLINK_POLICY_NONE.
	hardLinkNone uint32 = 0
)

// syncRegistration mirrors CF_SYNC_REGISTRATION (72 bytes on amd64: three
// explicit 4-byte gaps pad the DWORD fields up to the next pointer-aligned
// field, verified in types_test.go).
type syncRegistration struct {
	StructSize             uint32
	_                      uint32
	ProviderName           *uint16
	ProviderVersion        *uint16
	SyncRootIdentity       uintptr
	SyncRootIdentityLength uint32
	_                      uint32
	FileIdentity           uintptr
	FileIdentityLength     uint32
	_                      uint32
	ProviderID             guid
}

// syncPolicies mirrors CF_SYNC_POLICIES (24 bytes on amd64, no padding).
type syncPolicies struct {
	StructSize            uint32
	Hydration             hydrationPolicy
	Population            populationPolicy
	InSync                uint32
	HardLink              uint32
	PlaceholderManagement uint32
}

// connectionKey mirrors CF_CONNECTION_KEY, confirmed as `typedef LARGE_INTEGER
// CF_CONNECTION_KEY` against a real (if imperfect -- see syscall_windows.go's
// ConnectSyncRoot doc comment) mirror of cfapi.h. At exactly 8 bytes it is
// eligible for register (not hidden-reference) passing under the Windows x64
// ABI, which is what lets CfDisconnectSyncRoot take it by value.
type connectionKey int64

// transferKey and requestKey mirror CF_TRANSFER_KEY and CF_REQUEST_KEY.
// Not independently confirmed the way connectionKey was -- no MS Learn page
// gives their underlying definition -- but both follow the same "opaque key"
// naming pattern as CF_CONNECTION_KEY, and the mingw-w64 stub (imperfect
// elsewhere, but exact on every struct shape cross-checked so far) declares
// both as LARGE_INTEGER too. Treated as 8 bytes on that basis.
type transferKey int64
type requestKey int64

// callbackInfoView mirrors the CF_CALLBACK_INFO prefix through RequestKey --
// deliberately not the whole struct. CF_CALLBACK_INFO carries fields this
// package has no use for yet (VolumeGuidName, ProcessInfo, ...), and getting
// one of their types wrong would silently misalign everything after it. This
// view only needs to be exact through the fields FetchData actually reads
// (TransferKey, CorrelationVector, RequestKey) to build a CF_OPERATION_INFO;
// reading a correctly-offset prefix of a larger real struct is safe even
// though this type's own declared size is smaller than the real one.
type callbackInfoView struct {
	StructSize             uint32
	_                      uint32
	ConnectionKey          connectionKey
	CallbackContext        uintptr
	VolumeGuidName         *uint16
	VolumeDosName          *uint16
	VolumeSerialNumber     uint32
	_                      uint32
	SyncRootFileId         int64
	SyncRootIdentity       uintptr
	SyncRootIdentityLength uint32
	_                      uint32
	FileId                 int64
	FileSize               int64
	FileIdentity           uintptr
	FileIdentityLength     uint32
	_                      uint32
	NormalizedPath         *uint16
	TransferKey            transferKey
	PriorityHint           byte
	_                      [7]byte
	CorrelationVector      uintptr
	ProcessInfo            uintptr
	RequestKey             requestKey
}

// callbackProcessInfoView mirrors the stable prefix of CF_PROCESS_INFO through
// ApplicationId. CommandLine and SessionId were appended in Windows 10 1803,
// so keeping only this prefix is safe on every Cloud Files platform version.
type callbackProcessInfoView struct {
	StructSize    uint32
	ProcessID     uint32
	ImagePath     *uint16
	PackageName   *uint16
	ApplicationID *uint16
}

// placeholderBasicInfo mirrors CF_PLACEHOLDER_BASIC_INFO through
// FileIdentityLength. FileIdentity is a trailing variable-length array, so
// this is a header only; CfGetPlaceholderInfo writes as much of the struct as
// fits and reports ERROR_MORE_DATA for the rest (PlaceholderPinState relies
// on that).
type placeholderBasicInfo struct {
	PinState           uint32
	InSyncState        uint32
	FileID             int64
	SyncRootFileID     int64
	FileIdentityLength uint32
}

// placeholderInfoBasic is CF_PLACEHOLDER_INFO_BASIC (0), the
// CF_PLACEHOLDER_INFO_CLASS value selecting placeholderBasicInfo.
const placeholderInfoBasic uint32 = 0

// operationInfo mirrors CF_OPERATION_INFO (48 bytes on amd64, no padding).
type operationInfo struct {
	StructSize        uint32
	Type              uint32
	ConnectionKey     connectionKey
	TransferKey       transferKey
	CorrelationVector uintptr
	SyncStatus        uintptr
	RequestKey        requestKey
}

const (
	// operationTypeTransferData is CF_OPERATION_TYPE_TRANSFER_DATA (0):
	// first member of CF_OPERATION_TYPE in both the Microsoft Learn union
	// documentation order and the cross-checked stub, so 0 by ordinary C
	// enum numbering regardless of the two sources' disagreement over what
	// comes after it.
	operationTypeTransferData uint32 = 0
	// transferDataFlagNone is CF_OPERATION_TRANSFER_DATA_FLAG_NONE (0), the
	// only value CfExecute's documentation allows for this field.
	transferDataFlagNone uint32 = 0
	// statusSuccess is NTSTATUS STATUS_SUCCESS (0).
	statusSuccess int32 = 0
	// statusTransferFailed is a generic non-zero, non-STATUS_CLOUD_FILE_*
	// failure status. CfExecute's documentation states any such value is
	// converted to STATUS_CLOUD_FILE_UNSUCCESSFUL by the platform, so an
	// exact STATUS_CLOUD_FILE_* code is not needed just to report failure.
	statusTransferFailed int32 = -1
	// operationTypeTransferPlaceholders is CF_OPERATION_TYPE_TRANSFER_PLACEHOLDERS
	// (4): fifth member of CF_OPERATION_TYPE by ordinary C enum numbering
	// (TRANSFER_DATA, RETRIEVE_DATA, ACK_DATA, RESTART_HYDRATION,
	// TRANSFER_PLACEHOLDERS), per the Microsoft Learn enum page.
	operationTypeTransferPlaceholders uint32 = 4
	// transferPlaceholdersFlagDisableOnDemandPopulation is
	// CF_OPERATION_TRANSFER_PLACEHOLDERS_FLAG_DISABLE_ON_DEMAND_POPULATION
	// (0x2): "prevents further CF_CALLBACK_TYPE_FETCH_PLACEHOLDERS
	// callbacks" for the directory. Connection.CompletePlaceholders always
	// sets this, on a zero-entry response -- see its own comment in
	// syscall_windows.go for why FETCH_PLACEHOLDERS is answered this way
	// rather than actually populated.
	transferPlaceholdersFlagDisableOnDemandPopulation uint32 = 0x2
)

// operationParametersTransferPlaceholders mirrors the TransferPlaceholders
// arm of the CF_OPERATION_PARAMETERS union (40 bytes on amd64, the same
// "ParamSize plus 4 bytes of padding, then the arm starting at offset 8"
// layout already confirmed for operationParametersTransferData).
type operationParametersTransferPlaceholders struct {
	ParamSize             uint32
	_                     uint32
	Flags                 uint32
	CompletionStatus      int32
	PlaceholderTotalCount int64
	PlaceholderArray      uintptr
	PlaceholderCount      uint32
	EntriesProcessed      uint32
}

// callbackParametersFetchData mirrors the FetchData arm of the
// CF_CALLBACK_PARAMETERS union (56 bytes on amd64). Read-only in this
// package -- the platform fills this in before invoking FETCH_DATA, it is
// never constructed here the way operationParametersTransferData is.
//
// The union in CF_CALLBACK_PARAMETERS holds LARGE_INTEGER members, so it is
// 8-byte aligned and starts at offset 8, after 4 bytes of padding -- the same
// layout as CF_OPERATION_PARAMETERS below. This struct (and the three
// completion arms) once put the arm at offset 4, which read every field from
// 4 bytes too early: RequiredFileOffset came from Flags plus padding (so 0),
// RequiredLength from the real offset (so usually 0 -- the "firefox and
// Photos send RequiredLength 0" observation), and RENAME_COMPLETION's
// SourcePath from padding, always nil. Seen on real Windows as every local
// rename uploading a second copy.
type callbackParametersFetchData struct {
	ParamSize             uint32
	_                     uint32
	Flags                 uint32
	_                     uint32
	RequiredFileOffset    int64
	RequiredLength        int64
	OptionalFileOffset    int64
	OptionalLength        int64
	LastDehydrationTime   int64
	LastDehydrationReason uint32
	_                     uint32
}

// operationParametersTransferData mirrors the TransferData arm of the
// CF_OPERATION_PARAMETERS union (40 bytes on amd64). Per CfExecute's
// documentation, ParamSize must equal this arm's own offset within the union
// (8, after ParamSize plus the padding to the union's 8-byte alignment) plus
// its size -- which is exactly unsafe.Sizeof(operationParametersTransferData{}),
// since that offset is baked into this type's own layout.
type operationParametersTransferData struct {
	ParamSize        uint32
	_                uint32
	Flags            uint32
	CompletionStatus int32
	Buffer           uintptr
	Offset           int64
	Length           int64
}

const (
	// callbackTypeFetchData is CF_CALLBACK_TYPE_FETCH_DATA (0): the platform
	// asking for a byte range of a dehydrated placeholder.
	callbackTypeFetchData uint32 = 0
	// callbackTypeCancelFetchData is CF_CALLBACK_TYPE_CANCEL_FETCH_DATA (1).
	// Windows emits it when the application gives up a pending hydration.
	callbackTypeCancelFetchData uint32 = 1
	// callbackTypeFetchPlaceholders is CF_CALLBACK_TYPE_FETCH_PLACEHOLDERS
	// (3): the platform asking for a directory's entries. Registered even
	// though this probe never enumerates a directory, because the
	// documentation is ambiguous about whether a non-ALWAYS_FULL population
	// policy requires it to be present in the table at all, versus only when
	// actually triggered.
	callbackTypeFetchPlaceholders uint32 = 3
	// callbackTypeNotifyFileCloseCompletion is
	// CF_CALLBACK_TYPE_NOTIFY_FILE_CLOSE_COMPLETION (6): "a placeholder ...
	// that has been previously opened for read/write/delete access is now
	// closed. The user application ... is not blocked. No response is
	// expected" -- an ordinary notification, not a request needing a
	// CfExecute reply, per the CF_CALLBACK_TYPE enum page. This is how a
	// local edit through Explorer or another application is discovered; see
	// handleCloseCompletion in cfapi.go for why it is a heuristic (a stat
	// comparison) rather than something this callback states directly --
	// its own CF_CALLBACK_PARAMETERS arm carries only a Flags field.
	callbackTypeNotifyFileCloseCompletion uint32 = 6
	// callbackTypeNotifyDeleteCompletion is CF_CALLBACK_TYPE_NOTIFY_DELETE_COMPLETION
	// (10), the after-the-fact, no-reply-expected sibling of
	// CF_CALLBACK_TYPE_NOTIFY_DELETE (9). NOTIFY_DELETE itself is not
	// registered: the platform documents it as blocking the user's delete
	// until the sync provider responds via CfExecute, which this package
	// does not implement -- registering it with no reply would mean a real
	// delete hangs for the full 60-second callback timeout instead of
	// completing immediately, the same class of gap FETCH_PLACEHOLDERS
	// already accepts elsewhere in this package for the analogous reason.
	callbackTypeNotifyDeleteCompletion uint32 = 10
	// callbackTypeNotifyRenameCompletion is CF_CALLBACK_TYPE_NOTIFY_RENAME_COMPLETION
	// (12), the same after-the-fact, no-reply-expected relationship to
	// CF_CALLBACK_TYPE_NOTIFY_RENAME (11) that DELETE_COMPLETION has to
	// DELETE, and NOTIFY_RENAME is skipped for the identical reason.
	callbackTypeNotifyRenameCompletion uint32 = 12
	// callbackTypeNone is CF_CALLBACK_TYPE_NONE, the CF_CALLBACK_REGISTRATION
	// array terminator. 0xffffffff per the Microsoft Learn enum page; the
	// mingw-w64 stub cross-checked elsewhere in this package has this wrong
	// as 0xFFFF, which is why it is not trusted for enum values.
	callbackTypeNone uint32 = 0xffffffff
)

// callbackParametersCloseCompletion mirrors the CloseCompletion arm of
// CF_CALLBACK_PARAMETERS: ParamSize, padding, then Flags at offset 8 (see
// callbackParametersFetchData for why the union starts there).
type callbackParametersCloseCompletion struct {
	ParamSize uint32
	_         uint32
	Flags     uint32
}

// closeCompletionFlagDeleted is CF_CALLBACK_CLOSE_COMPLETION_FLAG_DELETED
// (0x1): "set ... if the placeholder is deleted as a result of the close."
const closeCompletionFlagDeleted uint32 = 0x1

// callbackParametersDeleteCompletion mirrors the DeleteCompletion arm (8
// bytes, same shape as CloseCompletion: Flags is documented as always
// CF_CALLBACK_DELETE_COMPLETION_FLAG_NONE, but the field is kept for layout
// accuracy rather than omitted).
type callbackParametersDeleteCompletion struct {
	ParamSize uint32
	_         uint32
	Flags     uint32
}

// callbackParametersRenameCompletion mirrors the RenameCompletion arm: the
// union at offset 8 holds Flags, then 4 bytes of padding, then the
// SourcePath pointer at offset 16.
type callbackParametersRenameCompletion struct {
	ParamSize  uint32
	_          uint32
	Flags      uint32
	_          uint32
	SourcePath *uint16
}

// callbackRegistration mirrors CF_CALLBACK_REGISTRATION (16 bytes on amd64:
// Type is a 4-byte enum, padded to 8 to align the following function
// pointer).
type callbackRegistration struct {
	Type     uint32
	_        uint32
	Callback uintptr
}

// basicInfo mirrors FILE_BASIC_INFO (winbase.h), embedded in CF_FS_METADATA.
// 40 bytes on amd64: FileAttributes is padded to 8 so the struct's own size
// satisfies the 8-byte alignment its LARGE_INTEGER members require.
type basicInfo struct {
	CreationTime   int64
	LastAccessTime int64
	LastWriteTime  int64
	ChangeTime     int64
	FileAttributes uint32
	_              uint32
}

// fsMetadata mirrors CF_FS_METADATA (48 bytes on amd64).
type fsMetadata struct {
	BasicInfo basicInfo
	FileSize  int64
}

const (
	// placeholderCreateFlagDisableOnDemandPopulation is
	// CF_PLACEHOLDER_CREATE_FLAG_DISABLE_ON_DEMAND_POPULATION (0x1). Set on
	// every directory placeholder this package creates: FETCH_PLACEHOLDERS
	// is not implemented (see cfapi.go), so a directory must never be left
	// in the "partial, ask me later" state that flag's absence produces.
	// This is sound only because the engine creates every child through
	// CreatePlaceholder itself as the journal delivers it (doc.go); a
	// backend that populated directories lazily could not make this
	// simplification.
	placeholderCreateFlagDisableOnDemandPopulation uint32 = 0x1
	// placeholderCreateFlagMarkInSync is
	// CF_PLACEHOLDER_CREATE_FLAG_MARK_IN_SYNC (0x2). Server-originated
	// placeholders already describe the current remote state; omitting this
	// flag makes Explorer put an error overlay on every item.
	placeholderCreateFlagMarkInSync uint32 = 0x2
	// placeholderCreateFlagSupersede is CF_PLACEHOLDER_CREATE_FLAG_SUPERSEDE
	// (0x4): overwrite an existing placeholder's metadata instead of
	// failing because one is already there. upsert's ordinary path (a new
	// placeholder, or a metadata-only refresh) uses this; the one case that
	// needs CfUpdatePlaceholder instead -- a file whose etag changed while
	// it was hydrated here -- is handled by updateAndDehydrate, which is
	// the only reason this package opens a placeholder handle at all.
	placeholderCreateFlagSupersede uint32 = 0x4
	// createFlagNone is CF_CREATE_FLAG_NONE (0): process every entry in the
	// array even if one fails, per CfCreatePlaceholders' documented default.
	createFlagNone uint32 = 0
)

// CF_UPDATE_FLAGS values this package sends to CfUpdatePlaceholder. Only the
// two combined by updateAndDehydrate and Dehydrate; the numeric values are
// bit flags per the Microsoft Learn enum page, confirmed by
// CF_UPDATE_FLAG_NONE being 0 and every other member a distinct single bit.
const (
	// updateFlagMarkInSync is CF_UPDATE_FLAG_MARK_IN_SYNC (0x2): the platform
	// marks the placeholder in-sync on a successful update. Sent alongside
	// updateFlagDehydrate on the theory that a placeholder this package just
	// wrote server-fresh metadata into should read as in-sync afterward --
	// unverified, since CF_UPDATE_FLAG_VERIFY_IN_SYNC's precondition
	// (ERROR_CLOUD_FILE_NOT_IN_SYNC) has never been exercised on real
	// Windows by this package.
	updateFlagMarkInSync uint32 = 0x2
	// updateFlagDehydrate is CF_UPDATE_FLAG_DEHYDRATE (0x4): applicable to
	// files only, discards locally hydrated content after the metadata
	// update succeeds. Its own documentation: "the caller must acquire an
	// exclusive handle ... or data corruption can occur" -- see
	// openPlaceholderHandle's exclusive parameter in syscall_windows.go.
	updateFlagDehydrate uint32 = 0x4
)

// CF_PIN_STATE values, per the Microsoft Learn enum page's explicit numbering.
const (
	// pinStateInherit is CF_PIN_STATE_INHERIT (4): re-evaluate this
	// placeholder's pin state from its parent's, the platform's documented
	// behavior for a move -- the closest match to vfs.PinUnspecified's own
	// doc comment ("inherits from the parent folder"), which
	// CF_PIN_STATE_UNSPECIFIED (0, "the platform can decide freely") does
	// not actually mean.
	pinStateInherit uint32 = 4
	// pinStateUnpinned is CF_PIN_STATE_UNPINNED (2): matches vfs.PinOnline
	// ("keeps only a placeholder... may be evicted at any time").
	pinStateUnpinned uint32 = 2
	// pinStatePinned is CF_PIN_STATE_PINNED (1): matches vfs.PinOffline
	// ("downloads the item and does not evict it").
	pinStatePinned uint32 = 1
	// pinStateUnspecified is CF_PIN_STATE_UNSPECIFIED (0). Never a target for
	// vfs.PinState (see pinStateInherit); used only by updateAndDehydrate to
	// lift a pin for the moment it takes to dehydrate stale content.
	pinStateUnspecified uint32 = 0
)

// setPinFlagNone is CF_SET_PIN_FLAG_NONE (0). SetPin always uses this: the
// engine already calls it once per item as it walks a tree (see
// vfs.Volume's own doc comment on why every method must tolerate being
// called this way), so recursion there would duplicate work the caller
// already does.
const setPinFlagNone uint32 = 0

// setPinFlagRecurse is CF_SET_PIN_FLAG_RECURSE (0x1): apply the pin state to
// a directory handle and everything beneath it in one call. Used only by
// FreeUpSpace, against the mount root -- the one case where recursion is the
// point rather than a duplicate of what the caller already does one item at
// a time.
const setPinFlagRecurse uint32 = 0x1

// placeholderCreateInfo mirrors CF_PLACEHOLDER_CREATE_INFO (88 bytes on
// amd64: Result is padded to 8 to align the following int64 CreateUsn).
type placeholderCreateInfo struct {
	RelativeFileName   *uint16
	FsMetadata         fsMetadata
	FileIdentity       uintptr
	FileIdentityLength uint32
	Flags              uint32
	Result             int32
	_                  uint32
	CreateUsn          int64
}

// platformInfo mirrors CF_PLATFORM_INFO (12 bytes, no padding -- three
// same-size DWORDs). Diagnostic only: CfGetPlatformInfo's own documentation
// notes BuildNumber and RevisionNumber "change when the platform is
// serviced by a Windows update," which is directly relevant to diagnosing a
// working call that started failing after one.
type platformInfo struct {
	BuildNumber       uint32
	RevisionNumber    uint32
	IntegrationNumber uint32
}
