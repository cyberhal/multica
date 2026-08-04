//go:build !darwin && !linux

package execenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStateSeedDirectoryManifestFailsClosedWhenDestinationExists(t *testing.T) {
	source := t.TempDir()
	destination := t.TempDir()
	for _, root := range []string{filepath.Join(source, "directory"), filepath.Join(destination, "directory")} {
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	manifest := stateSeedManifest{entries: []stateSeedEntry{{
		sourceRelative: "directory", destinationRelative: "directory",
		kind: stateSeedDirectory, behavior: stateSeedWritableIfMissing,
	}}}
	if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("seedRuntimeState() error = %v, want unsupported directory seeding", err)
	}
}
