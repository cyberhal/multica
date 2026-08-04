package execenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeedRuntimeStateCopiesFixedManifestWithOwnedModes(t *testing.T) {
	source := t.TempDir()
	destination := t.TempDir()
	t.Cleanup(func() { _ = makeStateSeedTreeWritable(destination) })
	if err := os.WriteFile(filepath.Join(source, "auth.json"), []byte("source-auth"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(source, "settings"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "settings", "config.json"), []byte("source-config"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := stateSeedManifest{entries: []stateSeedEntry{
		{sourceRelative: "auth.json", destinationRelative: "mutable/auth.json", kind: stateSeedFile, behavior: stateSeedWritableIfMissing},
		{sourceRelative: "settings", destinationRelative: "shared/settings", kind: stateSeedDirectory, behavior: stateSeedReadOnlyReplace},
		{sourceRelative: "optional", destinationRelative: "optional", kind: stateSeedFile, behavior: stateSeedWritableIfMissing, optional: true},
	}}
	if err := seedRuntimeState(source, destination, manifest); err != nil {
		t.Fatal(err)
	}
	mutable := filepath.Join(destination, "mutable", "auth.json")
	readOnly := filepath.Join(destination, "shared", "settings", "config.json")
	assertFileContents(t, mutable, "source-auth")
	assertFileContents(t, readOnly, "source-config")
	if got := fileMode(t, mutable); got != 0o600 {
		t.Fatalf("mutable seed mode = %#o, want 0600", got)
	}
	if got := fileMode(t, readOnly); got != 0o400 {
		t.Fatalf("read-only seed mode = %#o, want 0400", got)
	}
	if got := fileMode(t, filepath.Dir(readOnly)); got != 0o500 {
		t.Fatalf("read-only seed directory mode = %#o, want 0500", got)
	}

	if err := os.Chmod(mutable, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mutable, []byte("refreshed-locally"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "auth.json"), []byte("new-shared-auth"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(readOnly), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "settings", "config.json"), []byte("new-config"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seedRuntimeState(source, destination, manifest); err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, mutable, "refreshed-locally")
	assertFileContents(t, readOnly, "new-config")
	assertFileContents(t, filepath.Join(source, "auth.json"), "new-shared-auth")
}

func TestSeedRuntimeStateRejectsUnboundedOrEscapingInputs(t *testing.T) {
	validRoots := func(t *testing.T) (string, string) {
		t.Helper()
		source := t.TempDir()
		destination := t.TempDir()
		if err := os.WriteFile(filepath.Join(source, "file"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return source, destination
	}

	t.Run("relative escape", func(t *testing.T) {
		source, destination := validRoots(t)
		manifest := stateSeedManifest{entries: []stateSeedEntry{{sourceRelative: "file", destinationRelative: "../escape", kind: stateSeedFile, behavior: stateSeedWritableReplace}}}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "relative path") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})

	t.Run("manifest entry bound", func(t *testing.T) {
		source, destination := validRoots(t)
		manifest := stateSeedManifest{entries: make([]stateSeedEntry, maxStateSeedManifestEntries+1)}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "entries") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})

	t.Run("file size bound", func(t *testing.T) {
		source, destination := validRoots(t)
		large := filepath.Join(source, "large")
		file, err := os.Create(large)
		if err != nil {
			t.Fatal(err)
		}
		if err := file.Truncate(maxStateSeedFileBytes + 1); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		manifest := stateSeedManifest{entries: []stateSeedEntry{{sourceRelative: "large", destinationRelative: "large", kind: stateSeedFile, behavior: stateSeedWritableReplace}}}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "file byte limit") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})

	t.Run("source symlink", func(t *testing.T) {
		source, destination := validRoots(t)
		if err := os.Symlink(filepath.Join(source, "file"), filepath.Join(source, "link")); err != nil {
			t.Fatal(err)
		}
		manifest := stateSeedManifest{entries: []stateSeedEntry{{sourceRelative: "link", destinationRelative: "link", kind: stateSeedFile, behavior: stateSeedWritableReplace}}}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})

	t.Run("source ancestor symlink", func(t *testing.T) {
		source, destination := validRoots(t)
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "credential"), []byte("outside"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(source, "linked-directory")); err != nil {
			t.Fatal(err)
		}
		manifest := stateSeedManifest{entries: []stateSeedEntry{{sourceRelative: "linked-directory/credential", destinationRelative: "credential", kind: stateSeedFile, behavior: stateSeedWritableReplace}}}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(destination, "credential")); !os.IsNotExist(err) {
			t.Fatalf("outside credential was copied through source symlink: %v", err)
		}
	})

	t.Run("destination symlink", func(t *testing.T) {
		source, destination := validRoots(t)
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(destination, "state")); err != nil {
			t.Fatal(err)
		}
		manifest := stateSeedManifest{entries: []stateSeedEntry{{sourceRelative: "file", destinationRelative: "state/file", kind: stateSeedFile, behavior: stateSeedWritableReplace}}}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})

	t.Run("existing destination type mismatch", func(t *testing.T) {
		source, destination := validRoots(t)
		if err := os.Mkdir(filepath.Join(destination, "file"), 0o700); err != nil {
			t.Fatal(err)
		}
		manifest := stateSeedManifest{entries: []stateSeedEntry{{sourceRelative: "file", destinationRelative: "file", kind: stateSeedFile, behavior: stateSeedWritableIfMissing}}}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})

	t.Run("overlapping roots", func(t *testing.T) {
		source := t.TempDir()
		destination := filepath.Join(source, "destination")
		if err := os.Mkdir(destination, 0o700); err != nil {
			t.Fatal(err)
		}
		manifest := stateSeedManifest{}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})
}

func assertFileContents(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Fatalf("contents(%s) = %q, want %q", path, data, want)
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}
