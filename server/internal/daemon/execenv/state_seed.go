package execenv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxStateSeedManifestEntries       = 64
	maxStateSeedFiles                 = 256
	maxStateSeedDepth                 = 24
	maxStateSeedFileBytes       int64 = 4 << 20
	maxStateSeedTotalBytes      int64 = 16 << 20
)

type stateSeedKind uint8

const (
	stateSeedFile stateSeedKind = iota + 1
	stateSeedDirectory
)

type stateSeedBehavior uint8

const (
	stateSeedWritableIfMissing stateSeedBehavior = iota + 1
	stateSeedWritableReplace
	stateSeedReadOnlyReplace
)

// stateSeedManifest is intentionally internal. Provider adapters may declare
// compile-time/version-gated values in this package, but runtime, project, and
// user input cannot add paths or relax copy/read-only behavior.
type stateSeedManifest struct {
	entries []stateSeedEntry
}

type stateSeedEntry struct {
	sourceRelative      string
	destinationRelative string
	kind                stateSeedKind
	behavior            stateSeedBehavior
	optional            bool
}

type stateSeedBudget struct {
	files int
	bytes int64
}

func seedRuntimeState(sourceRoot, destinationRoot string, manifest stateSeedManifest) error {
	source, err := canonicalOwnedDirectory("state seed source root", sourceRoot)
	if err != nil {
		return err
	}
	destination, err := canonicalOwnedDirectory("state seed destination root", destinationRoot)
	if err != nil {
		return err
	}
	overlap, err := existingDirectoriesOverlap(source, destination)
	if err != nil {
		return fmt.Errorf("compare state seed roots: %w", err)
	}
	if overlap {
		return errors.New("state seed source and destination roots overlap")
	}
	if err := validateStateSeedManifest(manifest); err != nil {
		return err
	}

	budget := &stateSeedBudget{}
	destinationBudget := &stateSeedBudget{}
	for index, entry := range manifest.entries {
		if err := seedRuntimeStateEntry(source, destination, entry, budget, destinationBudget); err != nil {
			return fmt.Errorf("state seed entry %d: %w", index, err)
		}
	}
	return nil
}

func validateStateSeedManifest(manifest stateSeedManifest) error {
	if len(manifest.entries) > maxStateSeedManifestEntries {
		return fmt.Errorf("state seed manifest has %d entries, limit is %d", len(manifest.entries), maxStateSeedManifestEntries)
	}
	destinations := make([]string, 0, len(manifest.entries))
	for index, entry := range manifest.entries {
		source, err := cleanStateSeedRelativePath(entry.sourceRelative)
		if err != nil {
			return fmt.Errorf("state seed entry %d source relative path: %w", index, err)
		}
		destination, err := cleanStateSeedRelativePath(entry.destinationRelative)
		if err != nil {
			return fmt.Errorf("state seed entry %d destination relative path: %w", index, err)
		}
		if source != entry.sourceRelative || destination != entry.destinationRelative {
			return fmt.Errorf("state seed entry %d relative path must already be clean", index)
		}
		if entry.kind != stateSeedFile && entry.kind != stateSeedDirectory {
			return fmt.Errorf("state seed entry %d has unsupported source kind", index)
		}
		if entry.behavior != stateSeedWritableIfMissing && entry.behavior != stateSeedWritableReplace && entry.behavior != stateSeedReadOnlyReplace {
			return fmt.Errorf("state seed entry %d has unsupported copy behavior", index)
		}
		for _, prior := range destinations {
			if relativePathsOverlap(prior, destination) {
				return fmt.Errorf("state seed destinations %q and %q overlap", prior, destination)
			}
		}
		destinations = append(destinations, destination)
	}
	return nil
}

func seedRuntimeStateEntry(sourceRoot, destinationRoot string, entry stateSeedEntry, budget, destinationBudget *stateSeedBudget) error {
	if err := validateStateSeedAncestors(sourceRoot, entry.sourceRelative, false); err != nil {
		if entry.optional && os.IsNotExist(err) {
			return nil
		}
		return err
	}
	sourcePath := filepath.Join(sourceRoot, entry.sourceRelative)
	info, err := os.Lstat(sourcePath)
	if os.IsNotExist(err) && entry.optional {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat source: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("source %q is a symlink", sourcePath)
	}
	if entry.kind == stateSeedFile && !info.Mode().IsRegular() {
		return fmt.Errorf("source %q is not a regular file", sourcePath)
	}
	if entry.kind == stateSeedDirectory && !info.IsDir() {
		return fmt.Errorf("source %q is not a directory", sourcePath)
	}

	destinationPath := filepath.Join(destinationRoot, entry.destinationRelative)
	if err := ensureStateSeedDestinationParents(destinationRoot, entry.destinationRelative); err != nil {
		return err
	}
	if destinationInfo, statErr := os.Lstat(destinationPath); statErr == nil {
		if err := validateStateSeedDestinationNode(destinationPath, destinationInfo, 0, destinationBudget); err != nil {
			return err
		}
		if entry.kind == stateSeedFile && !destinationInfo.Mode().IsRegular() {
			return fmt.Errorf("state seed destination %q is not a regular file", destinationPath)
		}
		if entry.kind == stateSeedDirectory && !destinationInfo.IsDir() {
			return fmt.Errorf("state seed destination %q is not a directory", destinationPath)
		}
		if entry.behavior == stateSeedWritableIfMissing {
			return nil
		}
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("stat destination: %w", statErr)
	}

	stageRoot, err := os.MkdirTemp(destinationRoot, ".multica-state-seed-")
	if err != nil {
		return fmt.Errorf("create state seed staging directory: %w", err)
	}
	defer os.RemoveAll(stageRoot)
	if err := os.Chmod(stageRoot, 0o700); err != nil {
		return fmt.Errorf("secure state seed staging directory: %w", err)
	}
	staged := filepath.Join(stageRoot, "entry")
	readOnly := entry.behavior == stateSeedReadOnlyReplace
	if err := copyStateSeedSource(sourceRoot, entry.sourceRelative, staged, entry.kind, budget); err != nil {
		return err
	}
	if _, err := os.Lstat(destinationPath); err == nil {
		if err := makeStateSeedTreeWritable(destinationPath); err != nil {
			return fmt.Errorf("prepare state seed destination for replacement: %w", err)
		}
		if err := os.RemoveAll(destinationPath); err != nil {
			return fmt.Errorf("replace state seed destination: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat state seed destination before publish: %w", err)
	}
	if err := os.Rename(staged, destinationPath); err != nil {
		return fmt.Errorf("publish state seed destination: %w", err)
	}
	if readOnly {
		if err := setStateSeedTreeReadOnly(destinationPath); err != nil {
			_ = makeStateSeedTreeWritable(destinationPath)
			_ = os.RemoveAll(destinationPath)
			return err
		}
	}
	return nil
}

func cleanStateSeedRelativePath(path string) (string, error) {
	if strings.TrimSpace(path) == "" || filepath.IsAbs(path) {
		return "", errors.New("must be a non-empty relative path")
	}
	clean := filepath.Clean(path)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("must be a non-escaping relative path")
	}
	if len(strings.Split(clean, string(filepath.Separator))) > maxStateSeedDepth {
		return "", fmt.Errorf("relative path depth exceeds %d", maxStateSeedDepth)
	}
	return clean, nil
}

func validateStateSeedAncestors(root, relative string, create bool) error {
	components := strings.Split(filepath.Clean(relative), string(filepath.Separator))
	current := root
	for _, component := range components[:len(components)-1] {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) && create {
			if err := os.Mkdir(current, 0o700); err != nil {
				return fmt.Errorf("create state seed destination parent: %w", err)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("stat state seed path ancestor: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("state seed path ancestor %q is a symlink", current)
		}
		if !info.IsDir() {
			return fmt.Errorf("state seed path ancestor %q is not a directory", current)
		}
		if create {
			if err := requireCurrentProcessOwner(info); err != nil {
				return fmt.Errorf("state seed destination parent %q: %w", current, err)
			}
			if err := os.Chmod(current, 0o700); err != nil {
				return fmt.Errorf("secure state seed destination parent: %w", err)
			}
		}
	}
	return nil
}

func ensureStateSeedDestinationParents(root, relative string) error {
	return validateStateSeedAncestors(root, relative, true)
}

func validateStateSeedDestinationNode(path string, info os.FileInfo, depth int, budget *stateSeedBudget) error {
	if depth > maxStateSeedDepth {
		return fmt.Errorf("state seed destination depth exceeds %d", maxStateSeedDepth)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("state seed destination %q is a symlink", path)
	}
	if err := requireCurrentProcessOwner(info); err != nil {
		return fmt.Errorf("state seed destination %q: %w", path, err)
	}
	budget.files++
	if budget.files > maxStateSeedFiles {
		return fmt.Errorf("state seed destination file count exceeds %d", maxStateSeedFiles)
	}
	if info.Mode().IsRegular() {
		return nil
	}
	if !info.IsDir() {
		return fmt.Errorf("state seed destination %q is neither a file nor directory", path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("read state seed destination: %w", err)
	}
	for _, entry := range entries {
		childPath := filepath.Join(path, entry.Name())
		childInfo, err := os.Lstat(childPath)
		if err != nil {
			return fmt.Errorf("stat state seed destination child: %w", err)
		}
		if err := validateStateSeedDestinationNode(childPath, childInfo, depth+1, budget); err != nil {
			return err
		}
	}
	return nil
}

func setStateSeedTreeReadOnly(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("stat published state seed: %w", err)
	}
	if info.IsDir() {
		entries, err := os.ReadDir(path)
		if err != nil {
			return fmt.Errorf("read published state seed: %w", err)
		}
		for _, entry := range entries {
			if err := setStateSeedTreeReadOnly(filepath.Join(path, entry.Name())); err != nil {
				return err
			}
		}
		if err := os.Chmod(path, 0o500); err != nil {
			return fmt.Errorf("set state seed directory read-only: %w", err)
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("published state seed %q is not a regular file", path)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		return fmt.Errorf("set state seed file read-only: %w", err)
	}
	return nil
}

func makeStateSeedTreeWritable(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := os.Chmod(path, 0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := makeStateSeedTreeWritable(filepath.Join(path, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	return os.Chmod(path, 0o600)
}

func existingDirectoriesOverlap(left, right string) (bool, error) {
	contains, err := existingDirectoryContains(left, right)
	if err != nil || contains {
		return contains, err
	}
	return existingDirectoryContains(right, left)
}

func existingDirectoryContains(root, candidate string) (bool, error) {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return false, err
	}
	current := candidate
	for {
		info, err := os.Stat(current)
		if err != nil {
			return false, err
		}
		if os.SameFile(rootInfo, info) {
			return true, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false, nil
		}
		current = parent
	}
}

func relativePathsOverlap(left, right string) bool {
	if left == right {
		return true
	}
	separator := string(filepath.Separator)
	return strings.HasPrefix(left, right+separator) || strings.HasPrefix(right, left+separator)
}
