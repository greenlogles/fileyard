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
