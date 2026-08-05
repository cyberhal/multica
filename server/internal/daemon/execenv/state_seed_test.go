package execenv

import (
	"fmt"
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

	t.Run("equal roots", func(t *testing.T) {
		root := t.TempDir()
		if err := seedRuntimeState(root, root, stateSeedManifest{}); err == nil || !strings.Contains(err.Error(), "contains source") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})

	t.Run("destination contains source root", func(t *testing.T) {
		destination := t.TempDir()
		source := filepath.Join(destination, "source")
		if err := os.Mkdir(source, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := seedRuntimeState(source, destination, stateSeedManifest{}); err == nil || !strings.Contains(err.Error(), "contains source") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})
}

func TestSeedRuntimeStateRejectsSelectedSourcesOverlappingDestinationBeforeMutation(t *testing.T) {
	for _, testCase := range []struct {
		name           string
		unsafeRelative string
		unsafeKind     stateSeedKind
	}{
		{name: "source equals destination", unsafeRelative: filepath.Join("nested", "destination"), unsafeKind: stateSeedDirectory},
		{name: "source is inside destination", unsafeRelative: filepath.Join("nested", "destination", "input"), unsafeKind: stateSeedFile},
		{name: "source directory contains destination", unsafeRelative: "nested", unsafeKind: stateSeedDirectory},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			source := t.TempDir()
			destination := filepath.Join(source, "nested", "destination")
			if err := os.MkdirAll(destination, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(destination, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(source, "safe"), []byte("safe"), 0o600); err != nil {
				t.Fatal(err)
			}
			if testCase.unsafeKind == stateSeedFile {
				if err := os.WriteFile(filepath.Join(source, testCase.unsafeRelative), []byte("unsafe"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			manifest := stateSeedManifest{entries: []stateSeedEntry{
				{sourceRelative: "safe", destinationRelative: "published-safe", kind: stateSeedFile, behavior: stateSeedWritableReplace},
				{sourceRelative: testCase.unsafeRelative, destinationRelative: "unsafe", kind: testCase.unsafeKind, behavior: stateSeedWritableReplace},
			}}
			if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "overlaps destination") {
				t.Fatalf("seedRuntimeState() error = %v", err)
			}
			if _, err := os.Lstat(filepath.Join(destination, "published-safe")); !os.IsNotExist(err) {
				t.Fatalf("safe entry was published before later preflight failure: %v", err)
			}
			if got := fileMode(t, destination); got != 0o755 {
				t.Fatalf("destination mode = %#o, want unchanged 0755", got)
			}
		})
	}
}

func TestSeedRuntimeStatePreflightsAllSourceBudgetsBeforeMutation(t *testing.T) {
	t.Run("later per-file overflow", func(t *testing.T) {
		source := t.TempDir()
		destination := t.TempDir()
		if err := os.Chmod(destination, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, "safe"), []byte("safe"), 0o600); err != nil {
			t.Fatal(err)
		}
		large, err := os.Create(filepath.Join(source, "large"))
		if err != nil {
			t.Fatal(err)
		}
		if err := large.Truncate(maxStateSeedFileBytes + 1); err != nil {
			_ = large.Close()
			t.Fatal(err)
		}
		if err := large.Close(); err != nil {
			t.Fatal(err)
		}
		manifest := stateSeedManifest{entries: []stateSeedEntry{
			{sourceRelative: "safe", destinationRelative: "safe", kind: stateSeedFile, behavior: stateSeedWritableReplace},
			{sourceRelative: "large", destinationRelative: "large", kind: stateSeedFile, behavior: stateSeedWritableReplace},
		}}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "file byte limit") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(destination, "safe")); !os.IsNotExist(err) {
			t.Fatalf("safe entry was published before later source overflow: %v", err)
		}
		if got := fileMode(t, destination); got != 0o755 {
			t.Fatalf("destination mode = %#o, want unchanged 0755", got)
		}
	})

	t.Run("later total overflow", func(t *testing.T) {
		source := t.TempDir()
		destination := t.TempDir()
		manifest := stateSeedManifest{}
		for index := 0; index < 5; index++ {
			name := fmt.Sprintf("file-%d", index)
			file, err := os.Create(filepath.Join(source, name))
			if err != nil {
				t.Fatal(err)
			}
			if err := file.Truncate(maxStateSeedFileBytes); err != nil {
				_ = file.Close()
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			manifest.entries = append(manifest.entries, stateSeedEntry{
				sourceRelative: name, destinationRelative: name, kind: stateSeedFile, behavior: stateSeedWritableReplace,
			})
		}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "total byte limit") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(destination, "file-0")); !os.IsNotExist(err) {
			t.Fatalf("first entry was published before later total overflow: %v", err)
		}
	})
}

func TestSeedRuntimeStateTightensAndBoundsExistingWritableDestinations(t *testing.T) {
	t.Run("tightens existing file and directory modes", func(t *testing.T) {
		source := t.TempDir()
		destination := t.TempDir()
		if err := os.WriteFile(filepath.Join(source, "file"), []byte("source"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(source, "directory"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(destination, "file"), []byte("existing"), 0o666); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(destination, "directory"), 0o777); err != nil {
			t.Fatal(err)
		}
		child := filepath.Join(destination, "directory", "child")
		if err := os.WriteFile(child, []byte("existing-child"), 0o666); err != nil {
			t.Fatal(err)
		}
		manifest := stateSeedManifest{entries: []stateSeedEntry{
			{sourceRelative: "file", destinationRelative: "file", kind: stateSeedFile, behavior: stateSeedWritableIfMissing},
			{sourceRelative: "directory", destinationRelative: "directory", kind: stateSeedDirectory, behavior: stateSeedWritableIfMissing},
		}}
		if err := seedRuntimeState(source, destination, manifest); err != nil {
			t.Fatal(err)
		}
		assertFileContents(t, filepath.Join(destination, "file"), "existing")
		assertFileContents(t, child, "existing-child")
		for _, path := range []string{filepath.Join(destination, "file"), child} {
			if got := fileMode(t, path); got != 0o600 {
				t.Fatalf("mode(%s) = %#o, want 0600", path, got)
			}
		}
		if got := fileMode(t, filepath.Join(destination, "directory")); got != 0o700 {
			t.Fatalf("directory mode = %#o, want 0700", got)
		}
	})

	t.Run("rejects existing per-file byte overflow", func(t *testing.T) {
		source := t.TempDir()
		destination := t.TempDir()
		if err := os.WriteFile(filepath.Join(source, "file"), []byte("source"), 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := os.Create(filepath.Join(destination, "file"))
		if err != nil {
			t.Fatal(err)
		}
		if err := file.Truncate(maxStateSeedFileBytes + 1); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		manifest := stateSeedManifest{entries: []stateSeedEntry{{sourceRelative: "file", destinationRelative: "file", kind: stateSeedFile, behavior: stateSeedWritableIfMissing}}}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "file byte limit") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})

	t.Run("rejects existing total byte overflow", func(t *testing.T) {
		source := t.TempDir()
		destination := t.TempDir()
		if err := os.Mkdir(filepath.Join(source, "directory"), 0o700); err != nil {
			t.Fatal(err)
		}
		existing := filepath.Join(destination, "directory")
		if err := os.Mkdir(existing, 0o700); err != nil {
			t.Fatal(err)
		}
		for index := 0; index < 5; index++ {
			file, err := os.Create(filepath.Join(existing, fmt.Sprintf("file-%d", index)))
			if err != nil {
				t.Fatal(err)
			}
			if err := file.Truncate(maxStateSeedFileBytes); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
		manifest := stateSeedManifest{entries: []stateSeedEntry{{sourceRelative: "directory", destinationRelative: "directory", kind: stateSeedDirectory, behavior: stateSeedWritableIfMissing}}}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "total byte limit") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})
}

func TestSeedRuntimeStateDepthLimitIncludesRegularLeaves(t *testing.T) {
	makeDeepTree := func(t *testing.T, root string) {
		t.Helper()
		current := root
		for depth := 0; depth < maxStateSeedDepth; depth++ {
			current = filepath.Join(current, fmt.Sprintf("d-%02d", depth))
			if err := os.Mkdir(current, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(current, "leaf"), []byte("too-deep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("source leaf", func(t *testing.T) {
		source := t.TempDir()
		destination := t.TempDir()
		root := filepath.Join(source, "directory")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		makeDeepTree(t, root)
		manifest := stateSeedManifest{entries: []stateSeedEntry{{sourceRelative: "directory", destinationRelative: "directory", kind: stateSeedDirectory, behavior: stateSeedWritableReplace}}}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "tree depth") {
			t.Fatalf("seedRuntimeState() error = %v", err)
		}
	})

	t.Run("existing destination leaf", func(t *testing.T) {
		source := t.TempDir()
		destination := t.TempDir()
		if err := os.Mkdir(filepath.Join(source, "directory"), 0o700); err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(destination, "directory")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		makeDeepTree(t, root)
		manifest := stateSeedManifest{entries: []stateSeedEntry{{sourceRelative: "directory", destinationRelative: "directory", kind: stateSeedDirectory, behavior: stateSeedWritableIfMissing}}}
		if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "destination depth") {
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
