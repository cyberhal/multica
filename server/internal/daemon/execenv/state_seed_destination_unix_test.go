//go:build darwin || linux

package execenv

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// A pinned parent is safe to mutate, but it is no longer a valid publication
// target once its declared path resolves elsewhere. The post-publish check must
// also remove a result if the swap lands between the precheck and rename.
func TestStateSeedDestinationParentSwapFailsClosed(t *testing.T) {
	destinationRoot := t.TempDir()
	destinationRoot, err := filepath.EvalSymlinks(destinationRoot)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	parentPath := filepath.Join(destinationRoot, "parent")
	if err := os.Mkdir(parentPath, 0o700); err != nil {
		t.Fatal(err)
	}

	destinationInfo, err := os.Stat(destinationRoot)
	if err != nil {
		t.Fatal(err)
	}
	destination, err := openStateSeedDestination(destinationRoot, destinationInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	parent, err := destination.resolveParent("parent/state")
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	parentFD, leaf := parent.fd, parent.leaf
	stageFD, err := unix.Openat(destination.rootFD, "stage", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unix.Write(stageFD, []byte("new-state")); err != nil {
		_ = unix.Close(stageFD)
		t.Fatal(err)
	}
	if err := unix.Close(stageFD); err != nil {
		t.Fatal(err)
	}
	stageStat, exists, err := stateSeedStatAt(destination.rootFD, "stage")
	if err != nil || !exists {
		t.Fatalf("inspect stage: exists=%v err=%v", exists, err)
	}
	if err := destination.verifyParent(parent); err != nil {
		t.Fatalf("pre-swap parent verification failed: %v", err)
	}

	movedParent := filepath.Join(destinationRoot, "parent-pinned")
	if err := os.Rename(parentPath, movedParent); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, parentPath); err != nil {
		t.Fatal(err)
	}
	if err := renameStateSeedNoReplace(destination.rootFD, "stage", parentFD, leaf); err != nil {
		t.Fatal(err)
	}
	if err := destination.verifyParent(parent); err == nil {
		t.Fatal("renamed-away parent still passed textual-path verification")
	}
	if err := removeStateSeedNodeAt(parentFD, leaf, &stageStat); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(movedParent, "state")); !os.IsNotExist(err) {
		t.Fatalf("failed publication remained in renamed-away parent: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(outside, "state")); !os.IsNotExist(err) {
		t.Fatalf("symlink target received state: %v", err)
	}
}

func TestStateSeedDestinationRootSwapFailsClosed(t *testing.T) {
	base := t.TempDir()
	base, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(base, "state-root")
	if err := os.MkdirAll(filepath.Join(rootPath, "parent"), 0o700); err != nil {
		t.Fatal(err)
	}
	rootInfo, err := os.Stat(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	destination, err := openStateSeedDestination(rootPath, rootInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	parent, err := destination.resolveParent("parent/state")
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	movedRoot := filepath.Join(base, "state-root-moved")
	if err := os.Rename(rootPath, movedRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rootPath, "parent"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := destination.verifyParent(parent); err == nil {
		t.Fatal("replacement destination root passed textual-path verification")
	}
	if _, err := os.Lstat(filepath.Join(movedRoot, "parent", "state")); !os.IsNotExist(err) {
		t.Fatalf("root swap left a publication in the renamed root: %v", err)
	}
}

func TestStateSeedWritableDestinationRejectsExternalHardLink(t *testing.T) {
	source := t.TempDir()
	destination := t.TempDir()
	outside := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(filepath.Join(source, "credential"), []byte("seed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(destination, "credential")); err != nil {
		t.Fatal(err)
	}
	manifest := stateSeedManifest{entries: []stateSeedEntry{{
		sourceRelative: "credential", destinationRelative: "credential",
		kind: stateSeedFile, behavior: stateSeedWritableIfMissing,
	}}}
	if err := seedRuntimeState(source, destination, manifest); err == nil {
		t.Fatal("seedRuntimeState accepted a writable external hard link")
	}
	assertFileContents(t, outside, "outside")
	if got := fileMode(t, outside); got != 0o644 {
		t.Fatalf("outside mode = %#o, want 0644", got)
	}
}

func TestStateSeedSourceRejectsMappedDestinationAliasBeforeMutation(t *testing.T) {
	source := t.TempDir()
	destination := t.TempDir()
	sourceFile := filepath.Join(source, "credential")
	destinationFile := filepath.Join(destination, "credential")
	if err := os.WriteFile(sourceFile, []byte("shared"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(sourceFile, destinationFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(destination, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := stateSeedManifest{entries: []stateSeedEntry{{
		sourceRelative: "credential", destinationRelative: "credential",
		kind: stateSeedFile, behavior: stateSeedWritableIfMissing,
	}}}
	if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "aliases its mapped destination") {
		t.Fatalf("seedRuntimeState() error = %v", err)
	}
	assertFileContents(t, sourceFile, "shared")
	assertFileContents(t, destinationFile, "shared")
	if got := fileMode(t, sourceFile); got != 0o644 {
		t.Fatalf("aliased source mode = %#o, want unchanged 0644", got)
	}
	if got := fileMode(t, destination); got != 0o755 {
		t.Fatalf("destination mode = %#o, want unchanged 0755", got)
	}
}

func TestStateSeedSourceIdentitySwapFailsBeforeCopy(t *testing.T) {
	source, err := canonicalOwnedDirectory("test source", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	destination, err := canonicalOwnedDirectory("test destination", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sourceFile := filepath.Join(source, "credential")
	if err := os.WriteFile(sourceFile, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := stateSeedEntry{
		sourceRelative: "credential", destinationRelative: "credential",
		kind: stateSeedFile, behavior: stateSeedWritableReplace,
	}
	sourceInfo, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	destinationInfo, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := bindStateSeedSource(source, sourceInfo, destination, destinationInfo, entry, &stateSeedBudget{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(sourceFile, filepath.Join(source, "credential-original")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sourceFile, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	handle, err := openStateSeedDestination(destination, destinationInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	if err := handle.seed(source, entry, selected, &stateSeedBudget{}, &stateSeedBudget{}); err == nil || !strings.Contains(err.Error(), "changed after preflight") {
		t.Fatalf("seed after source swap error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(destination, "credential")); !os.IsNotExist(err) {
		t.Fatalf("source swap published replacement content: %v", err)
	}
}

func TestStateSeedMappedDestinationAliasSwapFailsBeforeMutation(t *testing.T) {
	source, err := canonicalOwnedDirectory("test source", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	destination, err := canonicalOwnedDirectory("test destination", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sourceFile := filepath.Join(source, "credential")
	if err := os.WriteFile(sourceFile, []byte("shared"), 0o644); err != nil {
		t.Fatal(err)
	}
	entry := stateSeedEntry{
		sourceRelative: "credential", destinationRelative: "credential",
		kind: stateSeedFile, behavior: stateSeedWritableIfMissing,
	}
	sourceInfo, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	destinationInfo, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := bindStateSeedSource(source, sourceInfo, destination, destinationInfo, entry, &stateSeedBudget{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(sourceFile, filepath.Join(destination, "credential")); err != nil {
		t.Fatal(err)
	}
	handle, err := openStateSeedDestination(destination, destinationInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	if err := handle.seed(source, entry, selected, &stateSeedBudget{}, &stateSeedBudget{}); err == nil || !strings.Contains(err.Error(), "aliases its mapped destination") {
		t.Fatalf("seed after destination alias swap error = %v", err)
	}
	if got := fileMode(t, sourceFile); got != 0o644 {
		t.Fatalf("aliased source mode = %#o, want unchanged 0644", got)
	}
}

func TestStateSeedPreflightRejectsUnsafeLaterDirectoryDescendant(t *testing.T) {
	source := t.TempDir()
	destination := t.TempDir()
	if err := os.Chmod(destination, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "safe"), []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(source, "directory")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(destination, "secret"), filepath.Join(directory, "unsafe-link")); err != nil {
		t.Fatal(err)
	}
	manifest := stateSeedManifest{entries: []stateSeedEntry{
		{sourceRelative: "safe", destinationRelative: "safe", kind: stateSeedFile, behavior: stateSeedWritableReplace},
		{sourceRelative: "directory", destinationRelative: "directory", kind: stateSeedDirectory, behavior: stateSeedWritableReplace},
	}}
	if err := seedRuntimeState(source, destination, manifest); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("seedRuntimeState() error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(destination, "safe")); !os.IsNotExist(err) {
		t.Fatalf("safe entry was published before unsafe directory descendant failed: %v", err)
	}
	if got := fileMode(t, destination); got != 0o755 {
		t.Fatalf("destination mode = %#o, want unchanged 0755", got)
	}
}

func TestOpenStateSeedRelativeDoesNotLeakDescriptors(t *testing.T) {
	root, err := canonicalOwnedDirectory("test source", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "nested", "credential"), []byte("seed"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Skipf("descriptor inventory unavailable: %v", err)
	}
	for index := 0; index < 256; index++ {
		fd, _, _, _, err := openStateSeedRelative(root, filepath.Join("nested", "credential"), "source")
		if err != nil {
			t.Fatal(err)
		}
		if err := unix.Close(fd); err != nil {
			t.Fatal(err)
		}
	}
	after, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	if growth := len(after) - len(before); growth > 4 {
		t.Fatalf("descriptor count grew by %d after repeated source traversal", growth)
	}
}

func TestStateSeedSourceRootSwapFailsBeforeCopy(t *testing.T) {
	base, err := canonicalOwnedDirectory("test base", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(base, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "credential"), []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	destination, err := canonicalOwnedDirectory("test destination", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entry := stateSeedEntry{
		sourceRelative: "credential", destinationRelative: "credential",
		kind: stateSeedFile, behavior: stateSeedWritableReplace,
	}
	sourceInfo, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	destinationInfo, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := bindStateSeedSource(source, sourceInfo, destination, destinationInfo, entry, &stateSeedBudget{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(source, filepath.Join(base, "source-original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "credential"), []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	handle, err := openStateSeedDestination(destination, destinationInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	if err := handle.seed(source, entry, selected, &stateSeedBudget{}, &stateSeedBudget{}); err == nil || !strings.Contains(err.Error(), "changed after preflight") {
		t.Fatalf("seed after source root swap error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(destination, "credential")); !os.IsNotExist(err) {
		t.Fatalf("source root swap published replacement content: %v", err)
	}
}

func TestStateSeedStagingEntryRejectsConcurrentAliasSwap(t *testing.T) {
	for _, testCase := range []struct {
		name string
		swap func(t *testing.T, destination *stateSeedDestination, stageFD int, stageName, outside string)
	}{
		{
			name: "symlink",
			swap: func(t *testing.T, _ *stateSeedDestination, stageFD int, _ string, outside string) {
				t.Helper()
				if err := unix.Symlinkat(outside, stageFD, "entry"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "external hardlink",
			swap: func(t *testing.T, destination *stateSeedDestination, _ int, stageName, outside string) {
				t.Helper()
				if err := os.Link(outside, filepath.Join(destination.rootPath, stageName, "entry")); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			root := t.TempDir()
			root, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			rootInfo, err := os.Stat(root)
			if err != nil {
				t.Fatal(err)
			}
			destination, err := openStateSeedDestination(root, rootInfo)
			if err != nil {
				t.Fatal(err)
			}
			defer destination.Close()
			stageName, stageFD, stageRootStat, err := createStateSeedStage(destination.rootFD)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(stageFD)
			defer func() { _ = removeStateSeedNodeAt(destination.rootFD, stageName, &stageRootStat) }()
			entryFD, err := unix.Openat(stageFD, "entry", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := unix.Write(entryFD, []byte("seed")); err != nil {
				_ = unix.Close(entryFD)
				t.Fatal(err)
			}
			if err := unix.Close(entryFD); err != nil {
				t.Fatal(err)
			}
			entryStat, exists, err := stateSeedStatAt(stageFD, "entry")
			if err != nil || !exists {
				t.Fatalf("inspect staging entry: exists=%v err=%v", exists, err)
			}
			snapshot, err := captureStateSeedTreeAt(stageFD, "entry", &entryStat, stateSeedFile)
			if err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(outside, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := unix.Unlinkat(stageFD, "entry", 0); err != nil {
				t.Fatal(err)
			}
			testCase.swap(t, destination, stageFD, stageName, outside)
			if err := validateStateSeedTreeAt(stageFD, "entry", stateSeedFile, snapshot); err == nil {
				t.Fatal("concurrent staging alias swap passed validation")
			}
			if err := chmodStateSeedNodeAt(stageFD, "entry", true, 0); err == nil {
				t.Fatal("concurrent staging alias swap reached chmod")
			}
			assertFileContents(t, outside, "outside")
			if got := fileMode(t, outside); got != 0o644 {
				t.Fatalf("outside mode = %#o, want 0644", got)
			}
			if err := removeStateSeedNodeAt(destination.rootFD, stageName, &stageRootStat); err != nil {
				t.Fatalf("clean up polluted staging tree: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(destination.rootPath, stageName)); !os.IsNotExist(err) {
				t.Fatalf("polluted staging tree remained after cleanup: %v", err)
			}
		})
	}
}

func TestStateSeedStagingSnapshotRejectsInjectedChild(t *testing.T) {
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	rootInfo, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	destination, err := openStateSeedDestination(root, rootInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	stageName, stageFD, stageRootStat, err := createStateSeedStage(destination.rootFD)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(stageFD)
	defer func() { _ = removeStateSeedNodeAt(destination.rootFD, stageName, &stageRootStat) }()
	if err := unix.Mkdirat(stageFD, "entry", 0o700); err != nil {
		t.Fatal(err)
	}
	entryFD, _, err := openStateSeedChild(stageFD, "entry", true, true, "test staging entry")
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(entryFD)
	entryStat, exists, err := stateSeedStatAt(stageFD, "entry")
	if err != nil || !exists {
		t.Fatalf("inspect staging entry: exists=%v err=%v", exists, err)
	}
	snapshot, err := captureStateSeedTreeAt(stageFD, "entry", &entryStat, stateSeedDirectory)
	if err != nil {
		t.Fatal(err)
	}
	injectedFD, err := unix.Openat(entryFD, "injected", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Close(injectedFD); err != nil {
		t.Fatal(err)
	}
	if err := validateStateSeedTreeAt(stageFD, "entry", stateSeedDirectory, snapshot); err == nil {
		t.Fatal("injected staging child passed full-tree snapshot validation")
	}
}

func TestStateSeedPublishedCleanupUnlinksInjectedSymlinkAndSpecialChild(t *testing.T) {
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	rootInfo, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	destination, err := openStateSeedDestination(root, rootInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	if err := unix.Mkdirat(destination.rootFD, "published", 0o700); err != nil {
		t.Fatal(err)
	}
	publishedFD, _, err := openStateSeedChild(destination.rootFD, "published", true, true, "test published state")
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(publishedFD)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := unix.Symlinkat(outside, publishedFD, "injected-link"); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(root, "published", "injected-fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	publishedStat, exists, err := stateSeedStatAt(destination.rootFD, "published")
	if err != nil || !exists {
		t.Fatalf("inspect published root: exists=%v err=%v", exists, err)
	}
	cause := errors.New("published validation failed")
	if err := cleanupPublishedStateSeed(destination.rootFD, "published", &publishedStat, cause); !errors.Is(err, cause) {
		t.Fatalf("cleanup result = %v, want original validation error", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "published")); !os.IsNotExist(err) {
		t.Fatalf("polluted published tree remained after cleanup: %v", err)
	}
	assertFileContents(t, outside, "outside")
}

func TestStateSeedStagingCleanupErrorJoinsOriginalFailure(t *testing.T) {
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	rootInfo, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	destination, err := openStateSeedDestination(root, rootInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	stageName, stageFD, stageStat, err := createStateSeedStage(destination.rootFD)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(root, stageName+"-moved")
	if err := os.Rename(filepath.Join(root, stageName), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, stageName), 0o700); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("copy failed")
	err = cleanupStateSeedStaging(cause, destination.rootFD, stageName, &stageStat, stageFD)
	if !errors.Is(err, cause) {
		t.Fatalf("cleanup result = %v, want original error", err)
	}
	if !strings.Contains(err.Error(), "clean up state seed staging directory") || !strings.Contains(err.Error(), "changed before removal") {
		t.Fatalf("cleanup result did not retain cleanup failure: %v", err)
	}
	if _, err := os.Stat(moved); err != nil {
		t.Fatalf("identity-mismatched original stage was unexpectedly removed: %v", err)
	}
}
