package repocache

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	privateObjectsMarkerSuffix     = ".private-objects-v2"
	privateObjectsPendingSuffix    = ".private-objects-v2.pending"
	legacyPrivateObjectsMarkerName = "multica-private-objects-v2"
	// A normal isolated clone stores bulk objects in packs. This ceiling keeps a
	// task-planted loose-file forest from retaining a capability lease forever.
	maxIsolatedGitWalkEntries = 2_000_000
)

// resolveCheckoutPath returns the only path checkout materialization may
// operate on: a direct child of the canonical task workdir. It rejects path
// tricks and unexpected filesystem nodes before any Git command can reset,
// clean, remove, or clone a checkout.
func resolveCheckoutPath(workDir, repoURL string) (string, error) {
	if strings.TrimSpace(repoURL) == "" {
		return "", fmt.Errorf("unsafe repository URL: empty")
	}
	canonicalWorkDir, err := filepath.Abs(workDir)
	if err != nil {
		return "", fmt.Errorf("resolve workdir: %w", err)
	}
	canonicalWorkDir, err = filepath.EvalSymlinks(canonicalWorkDir)
	if err != nil {
		return "", fmt.Errorf("resolve workdir symlinks: %w", err)
	}
	workDirInfo, err := os.Lstat(canonicalWorkDir)
	if err != nil {
		return "", fmt.Errorf("stat workdir: %w", err)
	}
	if !workDirInfo.IsDir() {
		return "", fmt.Errorf("workdir is not a directory: %s", canonicalWorkDir)
	}

	dirName := repoNameFromURL(repoURL)
	if !isSafeCheckoutBasename(dirName) {
		return "", fmt.Errorf("unsafe repository basename %q", dirName)
	}
	checkoutPath := filepath.Join(canonicalWorkDir, dirName)
	rel, err := filepath.Rel(canonicalWorkDir, checkoutPath)
	if err != nil || rel != dirName {
		return "", fmt.Errorf("checkout path escapes workdir")
	}

	leafInfo, err := os.Lstat(checkoutPath)
	if err == nil {
		if leafInfo.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("checkout path is a symlink: %s", checkoutPath)
		}
		if !leafInfo.IsDir() {
			return "", fmt.Errorf("checkout path is not a directory: %s", checkoutPath)
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("stat checkout path: %w", err)
	} else {
		return checkoutPath, nil
	}

	gitInfo, err := os.Lstat(filepath.Join(checkoutPath, ".git"))
	if os.IsNotExist(err) {
		return checkoutPath, nil
	}
	if err != nil {
		return "", fmt.Errorf("stat checkout .git: %w", err)
	}
	if gitInfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("checkout .git is a symlink: %s", checkoutPath)
	}
	if !gitInfo.IsDir() && !gitInfo.Mode().IsRegular() {
		return "", fmt.Errorf("checkout .git has unsupported type: %s", checkoutPath)
	}
	return checkoutPath, nil
}

func isSafeCheckoutBasename(name string) bool {
	if name == "" || name == "." || name == ".." || strings.EqualFold(name, ".git") ||
		filepath.IsAbs(name) || filepath.Base(name) != name || strings.ContainsAny(name, `/\`) {
		return false
	}
	for _, char := range name {
		if char < 0x20 || char == 0x7f {
			return false
		}
	}
	return true
}

func (c *Cache) isOwnedIsolatedCheckout(runner gitRunner, barePath, checkoutPath, repoURL string) bool {
	marked, _ := hasPrivateObjectMarker(checkoutPath, checkoutPath, repoURL)
	pending, _ := hasPrivateObjectPendingMarker(checkoutPath, checkoutPath, repoURL)
	return marked || pending || isIsolatedCheckout(runner, checkoutPath)
}

func verifyIsolatedCheckoutIdentity(runner gitRunner, barePath, checkoutPath, repoPath, repoURL string) error {
	if err := validateIsolatedGitDirectories(repoPath); err != nil {
		return err
	}
	marked, err := hasPrivateObjectMarker(checkoutPath, repoPath, repoURL)
	if err != nil {
		return err
	}
	if marked {
		return nil
	}
	pending, err := hasPrivateObjectPendingMarker(checkoutPath, repoPath, repoURL)
	if err != nil {
		return err
	}
	if pending {
		return nil
	}
	if !isIsolatedCheckout(runner, repoPath) {
		return fmt.Errorf("checkout is not a Multica isolated checkout")
	}
	origin, err := readCheckoutConfigValue(runner, repoPath, "remote.origin.url")
	if err != nil {
		return fmt.Errorf("resolve legacy isolated checkout origin: %w", err)
	}
	if origin != repoURL {
		return fmt.Errorf("isolated checkout origin %q does not match authorized repository", origin)
	}
	shared, err := hasSharedObjectWithCache(runner.ctx, barePath, repoPath)
	if err != nil {
		return err
	}
	if !shared {
		return fmt.Errorf("isolated checkout lacks daemon-owned identity proof")
	}
	return nil
}

func readCheckoutConfigValue(runner gitRunner, repoPath, key string) (string, error) {
	configPath := filepath.Join(repoPath, ".git", "config")
	out, err := runner.output("config", "--no-includes", "--file", configPath, "--get", key)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func hasSharedObjectWithCache(ctx context.Context, barePath, repoPath string) (bool, error) {
	objectsPath := filepath.Join(repoPath, ".git", "objects")
	found := false
	entries := 0
	err := filepath.WalkDir(objectsPath, func(path string, entry os.DirEntry, walkErr error) error {
		if err := checkIsolatedGitWalkBudget(ctx, &entries); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("object store contains symlink: %s", path)
		}
		if entry.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(objectsPath, path)
		if err != nil {
			return err
		}
		cacheInfo, err := os.Stat(filepath.Join(barePath, "objects", rel))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if os.SameFile(info, cacheInfo) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}

// ensurePrivateObjectStore upgrades an isolated checkout created before
// --no-hardlinks was introduced. No completion marker means the full walk is
// retried: replacing an already-private file with another private inode is
// harmless, while this rule makes interruption recovery deterministic.
func ensurePrivateObjectStore(runner gitRunner, barePath, checkoutPath, repoPath, repoURL string) (bool, error) {
	// The task could plant a symlink at any Git-written path (for example
	// logs/HEAD) before asking the daemon to reuse the checkout. Validate only
	// after quarantine has removed the tree from the task-writable namespace,
	// and before the first privileged Git command follows any metadata path.
	if err := validateGitMetadataTree(runner.ctx, repoPath); err != nil {
		return false, err
	}
	marked, err := hasPrivateObjectMarker(checkoutPath, repoPath, repoURL)
	if err != nil {
		return false, err
	}
	if marked {
		return false, nil
	}
	if err := verifyIsolatedCheckoutIdentity(runner, barePath, checkoutPath, repoPath, repoURL); err != nil {
		return false, err
	}
	if err := writePrivateObjectPendingMarker(checkoutPath, repoPath, repoURL); err != nil {
		return false, err
	}
	_ = os.Remove(filepath.Join(repoPath, ".git", legacyPrivateObjectsMarkerName))
	objectsPath := filepath.Join(repoPath, ".git", "objects")
	entries := 0
	err = filepath.WalkDir(objectsPath, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := checkIsolatedGitWalkBudget(runner.ctx, &entries); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("object store contains symlink: %s", path)
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("object store contains unsupported node: %s", path)
		}
		rel, err := filepath.Rel(objectsPath, path)
		if err != nil {
			return err
		}
		if filepath.ToSlash(rel) == "info/alternates" {
			return fmt.Errorf("isolated checkout object store contains alternates")
		}
		if err := replaceWithPrivateCopy(runner.ctx, path, info); err != nil {
			return fmt.Errorf("privatize object %s: %w", rel, err)
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("upgrade isolated object store: %w", err)
	}
	return true, nil
}

func hasPrivateObjectMarker(checkoutPath, repoPath, repoURL string) (bool, error) {
	return hasPrivateObjectProof(privateObjectMarkerPath(checkoutPath), checkoutPath, repoPath, repoURL)
}

func hasPrivateObjectPendingMarker(checkoutPath, repoPath, repoURL string) (bool, error) {
	return hasPrivateObjectProof(privateObjectPendingMarkerPath(checkoutPath), checkoutPath, repoPath, repoURL)
}

func hasPrivateObjectProof(markerPath, checkoutPath, repoPath, repoURL string) (bool, error) {
	info, err := os.Lstat(markerPath)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat private object marker: %w", err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("private object marker has unsupported type")
	}
	content, err := readFileLimited(markerPath, maxRepoMetadataReadBytes)
	if err != nil {
		return false, fmt.Errorf("read private object marker: %w", err)
	}
	want, err := privateObjectMarkerRecord(checkoutPath, repoPath, repoURL)
	if err != nil {
		return false, err
	}
	return string(content) == want, nil
}

func privateObjectMarkerPath(checkoutPath string) string {
	digest := sha256.Sum256([]byte(filepath.Clean(checkoutPath)))
	return filepath.Join(checkoutControlRootPath(checkoutPath), fmt.Sprintf("%x%s", digest, privateObjectsMarkerSuffix))
}

func privateObjectPendingMarkerPath(checkoutPath string) string {
	digest := sha256.Sum256([]byte(filepath.Clean(checkoutPath)))
	return filepath.Join(checkoutControlRootPath(checkoutPath), fmt.Sprintf("%x%s", digest, privateObjectsPendingSuffix))
}

func checkoutControlRootPath(checkoutPath string) string {
	workDir := filepath.Dir(checkoutPath)
	digest := sha256.Sum256([]byte(filepath.Clean(workDir)))
	return filepath.Join(filepath.Dir(workDir), fmt.Sprintf(".multica-checkouts-%x", digest))
}

func ensureCheckoutControlRoot(checkoutPath string) (string, error) {
	root := checkoutControlRootPath(checkoutPath)
	if err := os.Mkdir(root, 0o700); err != nil && !os.IsExist(err) {
		return "", fmt.Errorf("create checkout control root: %w", err)
	}
	info, err := os.Lstat(root)
	if err != nil {
		return "", fmt.Errorf("stat checkout control root: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("checkout control root is not a real directory")
	}
	if err := os.Chmod(root, 0o700); err != nil {
		return "", fmt.Errorf("protect checkout control root: %w", err)
	}
	return root, nil
}

func checkoutQuarantinePath(checkoutPath string) string {
	digest := sha256.Sum256([]byte(filepath.Clean(checkoutPath)))
	return filepath.Join(checkoutControlRootPath(checkoutPath), fmt.Sprintf("%x.quarantine", digest))
}

func moveCheckoutToQuarantine(directory *stableDirectory, checkoutPath string) (string, error) {
	if _, err := ensureCheckoutControlRoot(checkoutPath); err != nil {
		return "", err
	}
	quarantinePath := checkoutQuarantinePath(checkoutPath)
	if _, err := os.Lstat(quarantinePath); err == nil {
		return "", fmt.Errorf("checkout quarantine already exists")
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("stat checkout quarantine: %w", err)
	}
	if err := directory.verify(); err != nil {
		return "", err
	}
	if err := os.Rename(checkoutPath, quarantinePath); err != nil {
		return "", fmt.Errorf("quarantine checkout: %w", err)
	}
	quarantineInfo, err := os.Lstat(quarantinePath)
	openedInfo, openedErr := directory.file.Stat()
	if err != nil || openedErr != nil || quarantineInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(quarantineInfo, openedInfo) {
		verificationErr := fmt.Errorf("checkout changed while entering quarantine")
		if _, pathErr := os.Lstat(checkoutPath); os.IsNotExist(pathErr) {
			if restoreErr := os.Rename(quarantinePath, checkoutPath); restoreErr == nil {
				return "", verificationErr
			} else {
				return "", errors.Join(verificationErr, fmt.Errorf("restore unverified checkout: %w", restoreErr))
			}
		} else if pathErr != nil {
			return "", errors.Join(verificationErr, fmt.Errorf("stat checkout after quarantine verification: %w", pathErr))
		}
		// Both paths exist. Never delete a tree whose identity was not proven;
		// leave it in the daemon control root for explicit recovery.
		return "", fmt.Errorf("%w; unverified tree retained in checkout control root", verificationErr)
	}
	return quarantinePath, nil
}

func restoreQuarantinedCheckout(checkoutPath string) error {
	quarantinePath := checkoutQuarantinePath(checkoutPath)
	if _, err := os.Lstat(quarantinePath); err != nil {
		return fmt.Errorf("stat quarantined checkout: %w", err)
	}
	if _, err := os.Lstat(checkoutPath); err == nil {
		conflictPath := quarantinePath + ".conflict"
		_ = os.RemoveAll(conflictPath)
		if err := os.Rename(checkoutPath, conflictPath); err != nil {
			return fmt.Errorf("retire checkout created during materialization: %w", err)
		}
		defer os.RemoveAll(conflictPath)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat checkout publish path: %w", err)
	}
	if err := os.Rename(quarantinePath, checkoutPath); err != nil {
		return fmt.Errorf("restore quarantined checkout: %w", err)
	}
	return nil
}

func recoverQuarantinedCheckout(checkoutPath string) (bool, error) {
	quarantinePath := checkoutQuarantinePath(checkoutPath)
	if _, err := os.Lstat(quarantinePath); os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("stat interrupted checkout quarantine: %w", err)
	}
	if _, err := os.Lstat(checkoutPath); err == nil {
		return false, fmt.Errorf("checkout and interrupted quarantine both exist")
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if err := os.Rename(quarantinePath, checkoutPath); err != nil {
		return false, fmt.Errorf("recover interrupted checkout quarantine: %w", err)
	}
	return true, nil
}

func validateIsolatedGitDirectories(repoPath string) error {
	for _, relative := range []string{".git", filepath.Join(".git", "objects")} {
		path := filepath.Join(repoPath, relative)
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("stat isolated %s directory: %w", relative, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("isolated %s must be a real directory", relative)
		}
	}
	return nil
}

func validateGitMetadataTree(ctx context.Context, repoPath string) error {
	gitDir := filepath.Join(repoPath, ".git")
	if err := validateIsolatedGitDirectories(repoPath); err != nil {
		return err
	}
	entries := 0
	return filepath.WalkDir(gitDir, func(path string, entry os.DirEntry, walkErr error) error {
		if err := checkIsolatedGitWalkBudget(ctx, &entries); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("isolated Git metadata contains symlink: %s", path)
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("isolated Git metadata contains unsupported node: %s", path)
		}
		relative, err := filepath.Rel(gitDir, path)
		if err != nil {
			return err
		}
		normalized := filepath.ToSlash(relative)
		for _, forbidden := range []string{"commondir", "objects/info/alternates", "objects/info/http-alternates"} {
			if strings.EqualFold(normalized, forbidden) {
				return fmt.Errorf("isolated Git metadata contains external path redirect: %s", path)
			}
		}
		return nil
	})
}

func checkIsolatedGitWalkBudget(ctx context.Context, entries *int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	*entries++
	if *entries > maxIsolatedGitWalkEntries {
		return fmt.Errorf("isolated Git metadata exceeds %d entries", maxIsolatedGitWalkEntries)
	}
	return nil
}

func privateObjectMarkerRecord(checkoutPath, repoPath, repoURL string) (string, error) {
	if err := validateIsolatedGitDirectories(repoPath); err != nil {
		return "", err
	}
	gitIdentity, err := filesystemIdentity(filepath.Join(repoPath, ".git"))
	if err != nil {
		return "", fmt.Errorf("identify isolated .git directory: %w", err)
	}
	objectsIdentity, err := filesystemIdentity(filepath.Join(repoPath, ".git", "objects"))
	if err != nil {
		return "", fmt.Errorf("identify isolated object directory: %w", err)
	}
	checkoutDigest := sha256.Sum256([]byte(filepath.Clean(checkoutPath)))
	repoDigest := sha256.Sum256([]byte(repoURL))
	return fmt.Sprintf("version=2\ncheckout=%x\nrepo=%x\ngit=%s\nobjects=%s\n", checkoutDigest, repoDigest, gitIdentity, objectsIdentity), nil
}

func replaceWithPrivateCopy(ctx context.Context, path string, originalInfo os.FileInfo) (retErr error) {
	source, err := os.Open(path)
	if err != nil {
		return err
	}
	defer source.Close()
	openedInfo, err := source.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(originalInfo, openedInfo) {
		return fmt.Errorf("object changed while opening")
	}

	temp, err := os.CreateTemp(filepath.Dir(path), ".multica-private-object-")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		if retErr != nil {
			_ = os.Remove(tempPath)
		}
	}()
	if err := temp.Chmod(originalInfo.Mode().Perm()); err != nil {
		return err
	}
	if _, err := io.Copy(temp, contextReader{ctx: ctx, reader: source}); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(buffer []byte) (int, error) {
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	default:
		return r.reader.Read(buffer)
	}
}

// writeSafeIsolatedConfig replaces task-controlled local configuration before
// daemon Git mutates a reused checkout. Daemon commands also override hooks,
// fsmonitor, global config, and system attributes in their environment; the
// persisted config intentionally retains normal agent-side hook behavior.
func writeSafeIsolatedConfig(runner gitRunner, barePath, repoPath, repoURL string) (retErr error) {
	gitDir := filepath.Join(repoPath, ".git")
	probeConfig, err := probeGitFilesystemConfig(runner, repoPath)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(gitDir, ".multica-safe-config-")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		_ = os.Remove(tempPath)
		return err
	}
	defer func() {
		if retErr != nil {
			_ = os.Remove(tempPath)
		}
	}()
	if _, err := temp.Write(probeConfig); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}

	objectFormatOut, err := runner.output("-C", barePath, "rev-parse", "--show-object-format")
	if err != nil {
		return fmt.Errorf("resolve cache object format: %w", err)
	}
	objectFormat := strings.TrimSpace(string(objectFormatOut))
	partial := isPartialClone(runner, barePath)
	repositoryFormatVersion := "0"
	if objectFormat != "sha1" || partial {
		repositoryFormatVersion = "1"
	}
	settings := [][2]string{
		{"core.repositoryformatversion", repositoryFormatVersion},
		{"core.bare", "false"},
		{"core.logallrefupdates", "true"},
		{"remote.origin.url", repoURL},
		{"remote.origin.fetch", modernFetchRefspec},
		{isolatedCheckoutConfigKey, isolatedCheckoutConfigValue},
	}
	if objectFormat != "sha1" {
		settings = append(settings, [2]string{"extensions.objectformat", objectFormat})
	}
	if partial {
		settings = append(settings,
			[2]string{"extensions.partialclone", "origin"},
			[2]string{"remote.origin.promisor", "true"},
			[2]string{"remote.origin.partialclonefilter", partialCloneFilter},
		)
	}
	for _, setting := range settings {
		if out, err := runner.combinedOutput("config", "--file", tempPath, setting[0], setting[1]); err != nil {
			return fmt.Errorf("write safe checkout config %s: %s: %w", setting[0], strings.TrimSpace(string(out)), err)
		}
	}
	configFile, err := os.OpenFile(tempPath, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := configFile.Sync(); err != nil {
		_ = configFile.Close()
		return err
	}
	if err := configFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, filepath.Join(gitDir, "config")); err != nil {
		return err
	}
	return syncDirectory(gitDir)
}

// probeGitFilesystemConfig asks Git to detect filesystem-sensitive local core
// settings (for example ignorecase and precomposeunicode on macOS) in a
// daemon-owned directory on the same filesystem as the eventual checkout.
// Reused checkout config is task-controlled and cannot safely be copied.
func probeGitFilesystemConfig(runner gitRunner, repoPath string) ([]byte, error) {
	probePath, err := os.MkdirTemp(filepath.Dir(repoPath), ".multica-git-config-probe-")
	if err != nil {
		return nil, fmt.Errorf("create Git filesystem probe: %w", err)
	}
	defer os.RemoveAll(probePath)
	if out, err := runner.combinedOutput("init", "--quiet", "--template=", probePath); err != nil {
		return nil, fmt.Errorf("probe Git filesystem config: %s: %w", strings.TrimSpace(string(out)), err)
	}
	config, err := os.ReadFile(filepath.Join(probePath, ".git", "config"))
	if err != nil {
		return nil, fmt.Errorf("read Git filesystem probe config: %w", err)
	}
	return config, nil
}

func scrubGitRevisionOverrides(runner gitRunner, repoPath string) error {
	graftsPath := filepath.Join(repoPath, ".git", "info", "grafts")
	if err := os.Remove(graftsPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove Git grafts: %w", err)
	}
	out, err := runner.output("-C", repoPath, "for-each-ref", "--format=%(refname)", "refs/replace/")
	if err != nil {
		return fmt.Errorf("list Git replace refs: %w", err)
	}
	for _, ref := range strings.Fields(string(out)) {
		if deleteOut, err := runner.combinedOutput("-C", repoPath, "update-ref", "-d", ref); err != nil {
			return fmt.Errorf("delete Git replace ref %s: %s: %w", ref, strings.TrimSpace(string(deleteOut)), err)
		}
	}
	return nil
}

func verifyAndMarkPrivateObjectStore(runner gitRunner, checkoutPath, repoPath, repoURL string) error {
	if err := validateGitMetadataTree(runner.ctx, repoPath); err != nil {
		return err
	}
	if out, err := runner.withoutLazyFetch().combinedOutput(
		"-C", repoPath, "fsck", "--full", "--no-dangling",
	); err != nil {
		return fmt.Errorf("verify isolated object store: %s: %w", strings.TrimSpace(string(out)), err)
	}
	markerPath := privateObjectMarkerPath(checkoutPath)
	if _, err := ensureCheckoutControlRoot(checkoutPath); err != nil {
		return fmt.Errorf("create private object marker directory: %w", err)
	}
	record, err := privateObjectMarkerRecord(checkoutPath, repoPath, repoURL)
	if err != nil {
		return err
	}
	if err := writeFileAtomically(markerPath, []byte(record), 0o600); err != nil {
		return fmt.Errorf("write private object marker: %w", err)
	}
	pendingPath := privateObjectPendingMarkerPath(checkoutPath)
	if err := os.Remove(pendingPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove private object pending marker: %w", err)
	}
	if err := syncDirectory(filepath.Dir(markerPath)); err != nil {
		return fmt.Errorf("sync private object marker directory: %w", err)
	}
	return nil
}

func writePrivateObjectPendingMarker(checkoutPath, repoPath, repoURL string) error {
	markerPath := privateObjectPendingMarkerPath(checkoutPath)
	if _, err := ensureCheckoutControlRoot(checkoutPath); err != nil {
		return fmt.Errorf("create private object marker directory: %w", err)
	}
	record, err := privateObjectMarkerRecord(checkoutPath, repoPath, repoURL)
	if err != nil {
		return err
	}
	if err := writeFileAtomically(markerPath, []byte(record), 0o600); err != nil {
		return fmt.Errorf("write private object pending marker: %w", err)
	}
	return nil
}

func writeFileAtomically(path string, content []byte, mode os.FileMode) (retErr error) {
	temp, err := os.CreateTemp(filepath.Dir(path), ".multica-marker-")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		if retErr != nil {
			_ = os.Remove(tempPath)
		}
	}()
	if err := temp.Chmod(mode); err != nil {
		return err
	}
	if _, err := temp.Write(content); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
