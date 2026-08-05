//go:build darwin

package execenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStateSeedPhysicalRelationRejectsCaseAlias(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "Home")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "home")
	sourceInfo, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	aliasInfo, err := os.Stat(alias)
	if err != nil || !os.SameFile(sourceInfo, aliasInfo) {
		t.Skip("filesystem is case-sensitive")
	}
	destination := filepath.Join(alias, ".multica", "issue-state")
	if err := os.MkdirAll(destination, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "safe"), []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, ".multica", "issue-state", "unsafe"), []byte("destination"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := stateSeedManifest{entries: []stateSeedEntry{
		{sourceRelative: "safe", destinationRelative: "safe", kind: stateSeedFile, behavior: stateSeedWritableReplace},
		{sourceRelative: filepath.Join(".multica", "issue-state", "unsafe"), destinationRelative: "unsafe-copy", kind: stateSeedFile, behavior: stateSeedWritableReplace},
	}}
	if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "overlaps destination") {
		t.Fatalf("seedRuntimeState() error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(destination, "safe")); !os.IsNotExist(err) {
		t.Fatalf("safe entry was published before physical overlap failed: %v", err)
	}
}
