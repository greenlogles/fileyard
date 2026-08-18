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
	// "not currently supported by the platform."
	populationFull uint16 = 2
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
