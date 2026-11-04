package main

import (
	"bytes"
	"os"
	"testing"
)

func TestWindowsResourcesContainCurrentManifest(t *testing.T) {
	manifest, err := os.ReadFile("fileyard-sync.exe.manifest")
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"rsrc_windows_amd64.syso", "rsrc_windows_arm64.syso"} {
		t.Run(name, func(t *testing.T) {
			resource, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(resource, manifest) {
				t.Fatalf("%s does not contain the current Windows manifest; run go generate", name)
			}
		})
	}
}
