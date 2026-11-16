package cfapi

import (
	"testing"
	"unsafe"
)

// These sizes and offsets are what the CldApi.dll ABI expects, per the
// Microsoft Learn struct reference pages cited in types.go. This test runs
// on any GOOS/GOARCH=amd64 host -- it is checking Go's struct layout
// algorithm against a fixed external contract, not calling into Windows.
func TestSyncRegistrationLayoutMatchesCfApiH(t *testing.T) {
	var r syncRegistration
	if got, want := unsafe.Sizeof(r), uintptr(72); got != want {
		t.Fatalf("sizeof(syncRegistration) = %d, want %d", got, want)
	}
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"StructSize", unsafe.Offsetof(r.StructSize), 0},
		{"ProviderName", unsafe.Offsetof(r.ProviderName), 8},
		{"ProviderVersion", unsafe.Offsetof(r.ProviderVersion), 16},
		{"SyncRootIdentity", unsafe.Offsetof(r.SyncRootIdentity), 24},
		{"SyncRootIdentityLength", unsafe.Offsetof(r.SyncRootIdentityLength), 32},
		{"FileIdentity", unsafe.Offsetof(r.FileIdentity), 40},
		{"FileIdentityLength", unsafe.Offsetof(r.FileIdentityLength), 48},
		{"ProviderID", unsafe.Offsetof(r.ProviderID), 56},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("offsetof(syncRegistration.%s) = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestSyncPoliciesLayoutMatchesCfApiH(t *testing.T) {
	var p syncPolicies
	if got, want := unsafe.Sizeof(p), uintptr(24); got != want {
		t.Fatalf("sizeof(syncPolicies) = %d, want %d", got, want)
	}
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"StructSize", unsafe.Offsetof(p.StructSize), 0},
		{"Hydration", unsafe.Offsetof(p.Hydration), 4},
		{"Population", unsafe.Offsetof(p.Population), 8},
		{"InSync", unsafe.Offsetof(p.InSync), 12},
		{"HardLink", unsafe.Offsetof(p.HardLink), 16},
		{"PlaceholderManagement", unsafe.Offsetof(p.PlaceholderManagement), 20},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("offsetof(syncPolicies.%s) = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestCallbackRegistrationLayoutMatchesCfApiH(t *testing.T) {
	var r callbackRegistration
	if got, want := unsafe.Sizeof(r), uintptr(16); got != want {
		t.Fatalf("sizeof(callbackRegistration) = %d, want %d", got, want)
	}
	if got, want := unsafe.Offsetof(r.Callback), uintptr(8); got != want {
		t.Errorf("offsetof(callbackRegistration.Callback) = %d, want %d", got, want)
	}
}

func TestConnectionKeyIsRegisterSized(t *testing.T) {
	var k connectionKey
	if got, want := unsafe.Sizeof(k), uintptr(8); got != want {
		t.Fatalf("sizeof(connectionKey) = %d, want %d -- a size other than 8 changes it from register to hidden-reference passing under the Windows x64 ABI", got, want)
	}
}

func TestConnectFlagsMatchCfApiH(t *testing.T) {
	if got, want := connectFlagRequireFullFilePath, uint32(0x4); got != want {
		t.Fatalf("CF_CONNECT_FLAG_REQUIRE_FULL_FILE_PATH = %#x, want %#x", got, want)
	}
}

func TestCreatedPlaceholdersAreMarkedInSync(t *testing.T) {
	if got, want := placeholderCreateFlagMarkInSync, uint32(0x2); got != want {
		t.Fatalf("CF_PLACEHOLDER_CREATE_FLAG_MARK_IN_SYNC = %#x, want %#x", got, want)
	}
}

func TestCloudFileStatusCodesMatchNtStatusH(t *testing.T) {
	if got, want := statusCloudFileNotUnderSyncRoot, uint32(0xC000CF13); got != want {
		t.Fatalf("STATUS_CLOUD_FILE_NOT_UNDER_SYNC_ROOT = %#x, want %#x", got, want)
	}
}

func TestBasicInfoLayoutMatchesWinbaseH(t *testing.T) {
	var b basicInfo
	if got, want := unsafe.Sizeof(b), uintptr(40); got != want {
		t.Fatalf("sizeof(basicInfo) = %d, want %d", got, want)
	}
	if got, want := unsafe.Offsetof(b.FileAttributes), uintptr(32); got != want {
		t.Errorf("offsetof(basicInfo.FileAttributes) = %d, want %d", got, want)
	}
}

func TestFsMetadataLayoutMatchesCfApiH(t *testing.T) {
	var m fsMetadata
	if got, want := unsafe.Sizeof(m), uintptr(48); got != want {
		t.Fatalf("sizeof(fsMetadata) = %d, want %d", got, want)
	}
	if got, want := unsafe.Offsetof(m.FileSize), uintptr(40); got != want {
		t.Errorf("offsetof(fsMetadata.FileSize) = %d, want %d", got, want)
	}
}

func TestPlaceholderCreateInfoLayoutMatchesCfApiH(t *testing.T) {
	var p placeholderCreateInfo
	if got, want := unsafe.Sizeof(p), uintptr(88); got != want {
		t.Fatalf("sizeof(placeholderCreateInfo) = %d, want %d", got, want)
	}
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"RelativeFileName", unsafe.Offsetof(p.RelativeFileName), 0},
		{"FsMetadata", unsafe.Offsetof(p.FsMetadata), 8},
		{"FileIdentity", unsafe.Offsetof(p.FileIdentity), 56},
		{"FileIdentityLength", unsafe.Offsetof(p.FileIdentityLength), 64},
		{"Flags", unsafe.Offsetof(p.Flags), 68},
		{"Result", unsafe.Offsetof(p.Result), 72},
		{"CreateUsn", unsafe.Offsetof(p.CreateUsn), 80},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("offsetof(placeholderCreateInfo.%s) = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestCallbackInfoViewLayoutMatchesCfApiHPrefix(t *testing.T) {
	var v callbackInfoView
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"ConnectionKey", unsafe.Offsetof(v.ConnectionKey), 8},
		{"CallbackContext", unsafe.Offsetof(v.CallbackContext), 16},
		{"VolumeGuidName", unsafe.Offsetof(v.VolumeGuidName), 24},
		{"VolumeDosName", unsafe.Offsetof(v.VolumeDosName), 32},
		{"VolumeSerialNumber", unsafe.Offsetof(v.VolumeSerialNumber), 40},
		{"SyncRootFileId", unsafe.Offsetof(v.SyncRootFileId), 48},
		{"SyncRootIdentity", unsafe.Offsetof(v.SyncRootIdentity), 56},
		{"SyncRootIdentityLength", unsafe.Offsetof(v.SyncRootIdentityLength), 64},
		{"FileId", unsafe.Offsetof(v.FileId), 72},
		{"FileSize", unsafe.Offsetof(v.FileSize), 80},
		{"FileIdentity", unsafe.Offsetof(v.FileIdentity), 88},
		{"FileIdentityLength", unsafe.Offsetof(v.FileIdentityLength), 96},
		{"NormalizedPath", unsafe.Offsetof(v.NormalizedPath), 104},
		{"TransferKey", unsafe.Offsetof(v.TransferKey), 112},
		{"PriorityHint", unsafe.Offsetof(v.PriorityHint), 120},
		{"CorrelationVector", unsafe.Offsetof(v.CorrelationVector), 128},
		{"ProcessInfo", unsafe.Offsetof(v.ProcessInfo), 136},
		{"RequestKey", unsafe.Offsetof(v.RequestKey), 144},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("offsetof(callbackInfoView.%s) = %d, want %d", c.name, c.got, c.want)
		}
	}
	if got, want := unsafe.Sizeof(v), uintptr(152); got != want {
		t.Errorf("sizeof(callbackInfoView) = %d, want %d", got, want)
	}
}

func TestCallbackProcessInfoViewLayoutMatchesCfApiHPrefix(t *testing.T) {
	var p callbackProcessInfoView
	if got, want := unsafe.Offsetof(p.ProcessID), uintptr(4); got != want {
		t.Errorf("offsetof(callbackProcessInfoView.ProcessID) = %d, want %d", got, want)
	}
	if got, want := unsafe.Offsetof(p.ImagePath), uintptr(8); got != want {
		t.Errorf("offsetof(callbackProcessInfoView.ImagePath) = %d, want %d", got, want)
	}
	if got, want := unsafe.Offsetof(p.ApplicationID), uintptr(24); got != want {
		t.Errorf("offsetof(callbackProcessInfoView.ApplicationID) = %d, want %d", got, want)
	}
	if got, want := unsafe.Sizeof(p), uintptr(32); got != want {
		t.Errorf("sizeof(callbackProcessInfoView) = %d, want %d", got, want)
	}
}

func TestPlaceholderBasicInfoLayoutMatchesCfApiH(t *testing.T) {
	var b placeholderBasicInfo
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"PinState", unsafe.Offsetof(b.PinState), 0},
		{"InSyncState", unsafe.Offsetof(b.InSyncState), 4},
		{"FileID", unsafe.Offsetof(b.FileID), 8},
		{"SyncRootFileID", unsafe.Offsetof(b.SyncRootFileID), 16},
		{"FileIdentityLength", unsafe.Offsetof(b.FileIdentityLength), 24},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("offsetof(placeholderBasicInfo.%s) = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestOperationInfoLayoutMatchesCfApiH(t *testing.T) {
	var o operationInfo
	if got, want := unsafe.Sizeof(o), uintptr(48); got != want {
		t.Fatalf("sizeof(operationInfo) = %d, want %d", got, want)
	}
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"Type", unsafe.Offsetof(o.Type), 4},
		{"ConnectionKey", unsafe.Offsetof(o.ConnectionKey), 8},
		{"TransferKey", unsafe.Offsetof(o.TransferKey), 16},
		{"CorrelationVector", unsafe.Offsetof(o.CorrelationVector), 24},
		{"SyncStatus", unsafe.Offsetof(o.SyncStatus), 32},
		{"RequestKey", unsafe.Offsetof(o.RequestKey), 40},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("offsetof(operationInfo.%s) = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestOperationParametersTransferDataLayoutMatchesCfApiH(t *testing.T) {
	var p operationParametersTransferData
	if got, want := unsafe.Sizeof(p), uintptr(40); got != want {
		t.Fatalf("sizeof(operationParametersTransferData) = %d, want %d", got, want)
	}
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"Flags", unsafe.Offsetof(p.Flags), 8},
		{"CompletionStatus", unsafe.Offsetof(p.CompletionStatus), 12},
		{"Buffer", unsafe.Offsetof(p.Buffer), 16},
		{"Offset", unsafe.Offsetof(p.Offset), 24},
		{"Length", unsafe.Offsetof(p.Length), 32},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("offsetof(operationParametersTransferData.%s) = %d, want %d", c.name, c.got, c.want)
		}
	}
	// CfExecute's documented contract: ParamSize = offsetof(the union arm
	// used) + sizeof(that arm). Since this type IS that arm plus its own
	// leading ParamSize field, that contract collapses to "ParamSize equals
	// this type's own size" -- which is what CreateTransferData sets it to.
	if got, want := unsafe.Sizeof(p), uintptr(40); got != want {
		t.Errorf("operationParametersTransferData size %d does not equal its own documented ParamSize %d", got, want)
	}
}

func TestCallbackParametersFetchDataLayoutMatchesCfApiH(t *testing.T) {
	var p callbackParametersFetchData
	if got, want := unsafe.Sizeof(p), uintptr(64); got != want {
		t.Fatalf("sizeof(callbackParametersFetchData) = %d, want %d", got, want)
	}
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"Flags", unsafe.Offsetof(p.Flags), 8},
		{"RequiredFileOffset", unsafe.Offsetof(p.RequiredFileOffset), 16},
		{"RequiredLength", unsafe.Offsetof(p.RequiredLength), 24},
		{"OptionalFileOffset", unsafe.Offsetof(p.OptionalFileOffset), 32},
		{"OptionalLength", unsafe.Offsetof(p.OptionalLength), 40},
		{"LastDehydrationTime", unsafe.Offsetof(p.LastDehydrationTime), 48},
		{"LastDehydrationReason", unsafe.Offsetof(p.LastDehydrationReason), 56},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("offsetof(callbackParametersFetchData.%s) = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestOperationParametersTransferPlaceholdersLayoutMatchesCfApiH(t *testing.T) {
	var p operationParametersTransferPlaceholders
	if got, want := unsafe.Sizeof(p), uintptr(40); got != want {
		t.Fatalf("sizeof(operationParametersTransferPlaceholders) = %d, want %d", got, want)
	}
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"Flags", unsafe.Offsetof(p.Flags), 8},
		{"CompletionStatus", unsafe.Offsetof(p.CompletionStatus), 12},
		{"PlaceholderTotalCount", unsafe.Offsetof(p.PlaceholderTotalCount), 16},
		{"PlaceholderArray", unsafe.Offsetof(p.PlaceholderArray), 24},
		{"PlaceholderCount", unsafe.Offsetof(p.PlaceholderCount), 32},
		{"EntriesProcessed", unsafe.Offsetof(p.EntriesProcessed), 36},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("offsetof(operationParametersTransferPlaceholders.%s) = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestCallbackParametersCloseCompletionLayoutMatchesCfApiH(t *testing.T) {
	var p callbackParametersCloseCompletion
	if got, want := unsafe.Sizeof(p), uintptr(12); got != want {
		t.Fatalf("sizeof(callbackParametersCloseCompletion) = %d, want %d", got, want)
	}
	if got, want := unsafe.Offsetof(p.Flags), uintptr(8); got != want {
		t.Errorf("offsetof(callbackParametersCloseCompletion.Flags) = %d, want %d", got, want)
	}
}

func TestCallbackParametersDeleteCompletionLayoutMatchesCfApiH(t *testing.T) {
	var p callbackParametersDeleteCompletion
	if got, want := unsafe.Sizeof(p), uintptr(12); got != want {
		t.Fatalf("sizeof(callbackParametersDeleteCompletion) = %d, want %d", got, want)
	}
	if got, want := unsafe.Offsetof(p.Flags), uintptr(8); got != want {
		t.Errorf("offsetof(callbackParametersDeleteCompletion.Flags) = %d, want %d", got, want)
	}
}

func TestCallbackParametersRenameCompletionLayoutMatchesCfApiH(t *testing.T) {
	var p callbackParametersRenameCompletion
	if got, want := unsafe.Sizeof(p), uintptr(24); got != want {
		t.Fatalf("sizeof(callbackParametersRenameCompletion) = %d, want %d", got, want)
	}
	if got, want := unsafe.Offsetof(p.Flags), uintptr(8); got != want {
		t.Errorf("offsetof(callbackParametersRenameCompletion.Flags) = %d, want %d", got, want)
	}
	if got, want := unsafe.Offsetof(p.SourcePath), uintptr(16); got != want {
		t.Errorf("offsetof(callbackParametersRenameCompletion.SourcePath) = %d, want %d", got, want)
	}
}

func TestPlatformInfoLayoutMatchesCfApiH(t *testing.T) {
	var p platformInfo
	if got, want := unsafe.Sizeof(p), uintptr(12); got != want {
		t.Fatalf("sizeof(platformInfo) = %d, want %d", got, want)
	}
	if got, want := unsafe.Offsetof(p.RevisionNumber), uintptr(4); got != want {
		t.Errorf("offsetof(platformInfo.RevisionNumber) = %d, want %d", got, want)
	}
	if got, want := unsafe.Offsetof(p.IntegrationNumber), uintptr(8); got != want {
		t.Errorf("offsetof(platformInfo.IntegrationNumber) = %d, want %d", got, want)
	}
}
