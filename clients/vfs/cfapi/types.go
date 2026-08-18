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
)

// callbackParametersFetchData mirrors the FetchData arm of the
// CF_CALLBACK_PARAMETERS union (56 bytes on amd64). Read-only in this
// package -- the platform fills this in before invoking FETCH_DATA, it is
// never constructed here the way operationParametersTransferData is.
type callbackParametersFetchData struct {
	ParamSize             uint32
	Flags                 uint32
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
	// callbackTypeFetchPlaceholders is CF_CALLBACK_TYPE_FETCH_PLACEHOLDERS
	// (3): the platform asking for a directory's entries. Registered even
	// though this probe never enumerates a directory, because the
	// documentation is ambiguous about whether a non-ALWAYS_FULL population
	// policy requires it to be present in the table at all, versus only when
	// actually triggered.
	callbackTypeFetchPlaceholders uint32 = 3
	// callbackTypeNone is CF_CALLBACK_TYPE_NONE, the CF_CALLBACK_REGISTRATION
	// array terminator. 0xffffffff per the Microsoft Learn enum page; the
	// mingw-w64 stub cross-checked elsewhere in this package has this wrong
	// as 0xFFFF, which is why it is not trusted for enum values.
	callbackTypeNone uint32 = 0xffffffff
)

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
	// placeholderCreateFlagNone is CF_PLACEHOLDER_CREATE_FLAG_NONE (0).
	placeholderCreateFlagNone uint32 = 0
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
	// placeholderCreateFlagSupersede is CF_PLACEHOLDER_CREATE_FLAG_SUPERSEDE
	// (0x4): overwrite an existing placeholder's metadata instead of
	// failing because one is already there. UpdatePlaceholder uses this
	// rather than CfUpdatePlaceholder, which needs an open file handle this
	// package does not otherwise have a reason to acquire.
	placeholderCreateFlagSupersede uint32 = 0x4
	// createFlagNone is CF_CREATE_FLAG_NONE (0): process every entry in the
	// array even if one fails, per CfCreatePlaceholders' documented default.
	createFlagNone uint32 = 0
)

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
