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
