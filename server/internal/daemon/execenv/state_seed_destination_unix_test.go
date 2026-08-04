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
