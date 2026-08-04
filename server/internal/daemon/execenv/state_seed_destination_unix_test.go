//go:build darwin || linux

package execenv

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Pinning the destination parent must make a pathname swap a containment
// failure, never an escape. This deterministically exercises the same
// descriptor-relative remove and publish operations used by seed().
func TestStateSeedDestinationParentSwapCannotMutateSymlinkTarget(t *testing.T) {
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
	if err := os.WriteFile(filepath.Join(parentPath, "state"), []byte("old-state"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideState := filepath.Join(outside, "state")
	if err := os.WriteFile(outsideState, []byte("outside-sentinel"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outsideState, 0o666); err != nil {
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
	parentFD, leaf, err := destination.resolveParent("parent/state")
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(parentFD)
	budget := &stateSeedBudget{}
	existing, err := inspectStateSeedDestinationAt(parentFD, leaf, stateSeedFile, 0, budget, false)
	if err != nil {
		t.Fatal(err)
	}

	movedParent := filepath.Join(destinationRoot, "parent-pinned")
	if err := os.Rename(parentPath, movedParent); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, parentPath); err != nil {
		t.Fatal(err)
	}
	if err := removeStateSeedNodeAt(parentFD, leaf, existing); err != nil {
		t.Fatal(err)
	}
	stage := "stage"
	stageFD, err := unix.Openat(destination.rootFD, stage, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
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
	if err := renameStateSeedNoReplace(destination.rootFD, stage, parentFD, leaf); err != nil {
		t.Fatal(err)
	}

	assertFileContents(t, outsideState, "outside-sentinel")
	if got := fileMode(t, outsideState); got != 0o666 {
		t.Fatalf("outside mode = %#o, want 0666", got)
	}
	assertFileContents(t, filepath.Join(movedParent, "state"), "new-state")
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
