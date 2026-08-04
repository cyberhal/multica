// Package srt integrates a user-installed Anthropic Sandbox Runtime with
// Multica's agent process launcher.
package srt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

const (
	SupportedVersion = "0.0.67"
	packageName      = "@anthropic-ai/sandbox-runtime"
	minimumNodeMajor = 20
	minimumNodeMinor = 11
	probeOutputLimit = 64 << 10
)

// Installation is the canonical identity of one supported SRT installation.
// Every selected launch revalidates both digests before starting the bridge.
type Installation struct {
	NodePath      string
	SRTBinPath    string
	PackageRoot   string
	ModuleURL     string
	Version       string
	NodeSHA256    string
	PackageSHA256 string
}

// InstallationResolver locates and validates one user-installed SRT package.
type InstallationResolver interface {
	Resolve(ctx context.Context, pathEnv string) (Installation, error)
}

type installationResolver struct{}

// NewInstallationResolver returns the production installation resolver.
func NewInstallationResolver() InstallationResolver {
	return installationResolver{}
}

type packageManifest struct {
	Name    string            `json:"name"`
	Version string            `json:"version"`
	Type    string            `json:"type"`
	Main    string            `json:"main"`
	Bin     map[string]string `json:"bin"`
	Engines map[string]string `json:"engines"`
}

func (installationResolver) Resolve(ctx context.Context, pathEnv string) (Installation, error) {
	if runtime.GOOS == "windows" {
		return Installation{}, errors.New("anthropic-srt is unsupported on Windows; select legacy sandboxing")
	}

	nodeFound, err := lookPathIn(pathEnv, "node")
	if err != nil {
		return Installation{}, fmt.Errorf("anthropic-srt requires Node.js >=20.11 on daemon PATH: %w", err)
	}
	nodePath, err := canonicalFile(nodeFound)
	if err != nil {
		return Installation{}, fmt.Errorf("resolve Node.js executable %q: %w", nodeFound, err)
	}
	nodeSHA, err := hashFile(nodePath)
	if err != nil {
		return Installation{}, fmt.Errorf("hash Node.js executable %q before probe: %w", nodePath, err)
	}
	if err := validateNodeVersion(ctx, nodePath); err != nil {
		return Installation{}, err
	}
	if runtime.GOOS == "darwin" {
		if info, statErr := os.Stat("/usr/bin/sandbox-exec"); statErr != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return Installation{}, errors.New("anthropic-srt requires executable /usr/bin/sandbox-exec on macOS")
		}
	}

	srtFound, err := lookPathIn(pathEnv, "srt")
	if err != nil {
		return Installation{}, fmt.Errorf("anthropic-srt requires @anthropic-ai/sandbox-runtime@%s on daemon PATH: %w", SupportedVersion, err)
	}
	srtBinPath, err := canonicalFile(srtFound)
	if err != nil {
		return Installation{}, fmt.Errorf("resolve srt executable %q: %w", srtFound, err)
	}
	if filepath.Base(srtBinPath) != "cli.js" || filepath.Base(filepath.Dir(srtBinPath)) != "dist" {
		return Installation{}, fmt.Errorf("unsupported srt layout: %q resolves to %q; expected the canonical package dist/cli.js for %s@%s", srtFound, srtBinPath, packageName, SupportedVersion)
	}

	packageRoot := filepath.Dir(filepath.Dir(srtBinPath))
	packageSHA, err := hashPackageSurface(packageRoot)
	if err != nil {
		return Installation{}, fmt.Errorf("hash srt package %q before semantic probe: %w", packageRoot, err)
	}
	manifestPath := filepath.Join(packageRoot, "package.json")
	manifest, err := readManifest(manifestPath)
	if err != nil {
		return Installation{}, err
	}
	if manifest.Name != packageName {
		return Installation{}, fmt.Errorf("unsupported srt package at %q: name is %q, want %q", packageRoot, manifest.Name, packageName)
	}
	if manifest.Version != SupportedVersion {
		return Installation{}, fmt.Errorf("unsupported srt package version %q at %q; install %s@%s", manifest.Version, packageRoot, packageName, SupportedVersion)
	}
	if manifest.Type != "module" || filepath.ToSlash(strings.TrimPrefix(manifest.Main, "./")) != "dist/index.js" {
		return Installation{}, fmt.Errorf("unsupported srt module contract at %q: require type=module and main=./dist/index.js", manifestPath)
	}
	if filepath.ToSlash(strings.TrimPrefix(manifest.Bin["srt"], "./")) != "dist/cli.js" {
		return Installation{}, fmt.Errorf("unsupported srt bin contract at %q: require srt=dist/cli.js", manifestPath)
	}

	modulePath, err := canonicalFile(filepath.Join(packageRoot, "dist", "index.js"))
	if err != nil {
		return Installation{}, fmt.Errorf("resolve srt module dist/index.js under %q: %w", packageRoot, err)
	}
	if !pathWithin(packageRoot, modulePath) {
		return Installation{}, fmt.Errorf("reject srt module symlink escape: %q resolves outside package root %q", modulePath, packageRoot)
	}
	moduleURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(modulePath)}).String()
	if err := probeModule(ctx, nodePath, moduleURL); err != nil {
		return Installation{}, fmt.Errorf("validate srt library %q: %w", modulePath, err)
	}
	nodeSHAAfter, err := hashFile(nodePath)
	if err != nil {
		return Installation{}, fmt.Errorf("hash Node.js executable %q after probe: %w", nodePath, err)
	}
	if nodeSHAAfter != nodeSHA {
		return Installation{}, fmt.Errorf("Node.js identity changed while probing %q; retry from a stable installation", nodePath)
	}
	packageSHAAfter, err := hashPackageSurface(packageRoot)
	if err != nil {
		return Installation{}, fmt.Errorf("hash srt package %q after probe: %w", packageRoot, err)
	}
	if packageSHAAfter != packageSHA {
		return Installation{}, fmt.Errorf("srt package identity changed while probing %q; retry from a stable installation", packageRoot)
	}

	return Installation{
		NodePath:      nodePath,
		SRTBinPath:    srtBinPath,
		PackageRoot:   packageRoot,
		ModuleURL:     moduleURL,
		Version:       manifest.Version,
		NodeSHA256:    nodeSHA,
		PackageSHA256: packageSHA,
	}, nil
}

// Revalidate rejects an installation whose executable or package surface has
// changed since it was resolved.
func (i Installation) Revalidate() error {
	if runtime.GOOS == "windows" {
		return errors.New("anthropic-srt is unsupported on Windows; refusing to validate or launch SRT")
	}
	nodePath, err := canonicalFile(i.NodePath)
	if err != nil {
		return fmt.Errorf("revalidate Node.js executable %q: %w", i.NodePath, err)
	}
	if nodePath != i.NodePath {
		return fmt.Errorf("Node.js canonical path drifted from %q to %q", i.NodePath, nodePath)
	}
	nodeSHA, err := hashFile(nodePath)
	if err != nil {
		return fmt.Errorf("revalidate Node.js identity: %w", err)
	}
	if nodeSHA != i.NodeSHA256 {
		return fmt.Errorf("Node.js identity drift at %q: executable digest changed", nodePath)
	}
	if i.Version != SupportedVersion {
		return fmt.Errorf("srt installation identity has version %q, want %q", i.Version, SupportedVersion)
	}
	packageRoot, err := filepath.EvalSymlinks(i.PackageRoot)
	if err != nil {
		return fmt.Errorf("revalidate srt package root %q: %w", i.PackageRoot, err)
	}
	packageRoot, err = filepath.Abs(packageRoot)
	if err != nil {
		return fmt.Errorf("revalidate srt package root %q: %w", i.PackageRoot, err)
	}
	if packageRoot != i.PackageRoot {
		return fmt.Errorf("srt package canonical path drifted from %q to %q", i.PackageRoot, packageRoot)
	}
	manifestPath := filepath.Join(packageRoot, "package.json")
	manifest, err := readManifest(manifestPath)
	if err != nil {
		return fmt.Errorf("revalidate srt package manifest: %w", err)
	}
	if manifest.Name != packageName || manifest.Version != SupportedVersion || manifest.Version != i.Version {
		return fmt.Errorf("srt package manifest identity drift at %q", manifestPath)
	}
	if manifest.Type != "module" || filepath.ToSlash(strings.TrimPrefix(manifest.Main, "./")) != "dist/index.js" {
		return fmt.Errorf("srt module contract drift at %q", manifestPath)
	}
	if filepath.ToSlash(strings.TrimPrefix(manifest.Bin["srt"], "./")) != "dist/cli.js" {
		return fmt.Errorf("srt bin contract drift at %q", manifestPath)
	}
	srtBinPath, err := canonicalFile(i.SRTBinPath)
	if err != nil {
		return fmt.Errorf("revalidate srt executable %q: %w", i.SRTBinPath, err)
	}
	expectedBin := filepath.Join(packageRoot, "dist", "cli.js")
	if srtBinPath != expectedBin {
		return fmt.Errorf("srt executable identity drifted from %q to %q", expectedBin, srtBinPath)
	}
	modulePath, err := canonicalFile(filepath.Join(packageRoot, "dist", "index.js"))
	if err != nil {
		return fmt.Errorf("revalidate srt module: %w", err)
	}
	expectedModuleURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(modulePath)}).String()
	if i.ModuleURL != expectedModuleURL {
		return fmt.Errorf("srt module URL identity drifted from %q", expectedModuleURL)
	}
	packageSHA, err := hashPackageSurface(i.PackageRoot)
	if err != nil {
		return fmt.Errorf("revalidate srt package identity: %w", err)
	}
	if packageSHA != i.PackageSHA256 {
		return fmt.Errorf("srt package identity drift at %q: package surface changed; restart after verifying %s@%s", i.PackageRoot, packageName, SupportedVersion)
	}
	return nil
}

func lookPathIn(pathEnv, name string) (string, error) {
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("executable %q not found", name)
}

func canonicalFile(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("resolved path is not a regular file")
	}
	return filepath.Clean(real), nil
}

func validateNodeVersion(ctx context.Context, nodePath string) error {
	cmd := exec.CommandContext(ctx, nodePath, "--version")
	out, err := boundedCombinedOutput(cmd, probeOutputLimit)
	if err != nil {
		return fmt.Errorf("run Node.js version probe at %q: %w", nodePath, err)
	}
	version := strings.TrimSpace(string(out))
	major, minor, ok := parseNodeVersion(version)
	if !ok {
		return fmt.Errorf("parse Node.js version %q from %q", version, nodePath)
	}
	if major < minimumNodeMajor || (major == minimumNodeMajor && minor < minimumNodeMinor) {
		return fmt.Errorf("Node.js %s at %q is too old; anthropic-srt requires >=20.11", version, nodePath)
	}
	return nil
}

func parseNodeVersion(value string) (major, minor int, ok bool) {
	value = strings.TrimPrefix(strings.TrimSpace(value), "v")
	parts := strings.Split(value, ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	minor, err = strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, false
	}
	return major, minor, true
}

func readManifest(path string) (packageManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return packageManifest{}, fmt.Errorf("read srt package manifest %q: %w", path, err)
	}
	var manifest packageManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return packageManifest{}, fmt.Errorf("parse srt package manifest %q: %w", path, err)
	}
	return manifest, nil
}

const moduleProbe = `
const moduleURL = process.argv[1];
const loaded = await import(moduleURL);
const manager = loaded.SandboxManager;
const required = ["initialize", "wrapWithSandboxArgv", "checkDependencies", "cleanupAfterCommand", "reset"];
if (!manager || required.some((name) => typeof manager[name] !== "function")) {
  throw new Error("dist/index.js does not export the required SandboxManager API");
}
if (!loaded.SandboxRuntimeConfigSchema || typeof loaded.SandboxRuntimeConfigSchema.parse !== "function") {
  throw new Error("dist/index.js does not export SandboxRuntimeConfigSchema.parse");
}
const dependencies = await manager.checkDependencies();
process.stdout.write(JSON.stringify({errors: dependencies?.errors ?? [], warnings: dependencies?.warnings ?? []}));
`

func probeModule(ctx context.Context, nodePath, moduleURL string) error {
	cmd := exec.CommandContext(ctx, nodePath, "--input-type=module", "--eval", moduleProbe, moduleURL)
	cmd.Env = sanitizeProbeEnvironment(os.Environ())
	stdout, stderr, err := boundedOutput(cmd, probeOutputLimit)
	if err != nil {
		message := strings.TrimSpace(string(stderr))
		if message == "" {
			return fmt.Errorf("import/checkDependencies probe failed: %w", err)
		}
		return fmt.Errorf("import/checkDependencies probe failed: %w: %s", err, message)
	}
	var result struct {
		Errors   []string `json:"errors"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(stdout, &result); err != nil {
		return fmt.Errorf("module probe returned invalid JSON: %w", err)
	}
	if len(result.Errors) > 0 {
		return fmt.Errorf("SRT dependency check failed: %s", strings.Join(result.Errors, "; "))
	}
	return nil
}

func sanitizeProbeEnvironment(env []string) []string {
	clean := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || name == "SRT_DEBUG" {
			continue
		}
		clean = append(clean, entry)
	}
	return clean
}

func boundedOutput(cmd *exec.Cmd, limit int64) (stdout, stderr []byte, err error) {
	stdoutBuffer := &boundedBuffer{remaining: limit}
	stderrBuffer := &boundedBuffer{remaining: limit}
	cmd.Stdout = stdoutBuffer
	cmd.Stderr = stderrBuffer
	err = cmd.Run()
	return []byte(stdoutBuffer.builder.String()), []byte(stderrBuffer.builder.String()), err
}

func boundedCombinedOutput(cmd *exec.Cmd, limit int64) ([]byte, error) {
	output := &boundedBuffer{remaining: limit}
	cmd.Stdout = output
	cmd.Stderr = output
	err := cmd.Run()
	if err != nil {
		message := strings.TrimSpace(output.builder.String())
		if message == "" {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %s", err, message)
	}
	return []byte(output.builder.String()), nil
}

type boundedBuffer struct {
	builder   strings.Builder
	remaining int64
}

func (b *boundedBuffer) Write(data []byte) (int, error) {
	originalLen := len(data)
	if int64(len(data)) > b.remaining {
		data = data[:max(b.remaining, 0)]
	}
	if len(data) > 0 {
		_, _ = b.builder.Write(data)
		b.remaining -= int64(len(data))
	}
	return originalLen, nil
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func hashPackageSurface(packageRoot string) (string, error) {
	canonicalRoot, err := filepath.EvalSymlinks(packageRoot)
	if err != nil {
		return "", err
	}
	canonicalRoot, err = filepath.Abs(canonicalRoot)
	if err != nil {
		return "", err
	}

	var names []string
	roots := []string{"package.json", "dist", "vendor"}
	if _, statErr := os.Lstat(filepath.Join(canonicalRoot, "node_modules")); statErr == nil {
		roots = append(roots, "node_modules")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", statErr
	}
	for _, rel := range roots {
		path := filepath.Join(canonicalRoot, rel)
		if _, err := os.Lstat(path); err != nil {
			return "", fmt.Errorf("required package surface %q: %w", path, err)
		}
		if err := filepath.WalkDir(path, func(entryPath string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				return nil
			}
			entryRel, err := filepath.Rel(canonicalRoot, entryPath)
			if err != nil {
				return err
			}
			names = append(names, filepath.ToSlash(entryRel))
			return nil
		}); err != nil {
			return "", err
		}
	}
	sort.Strings(names)

	hash := sha256.New()
	for _, name := range names {
		path := filepath.Join(canonicalRoot, filepath.FromSlash(name))
		info, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		realPath := path
		marker := "file"
		linkTarget := ""
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err = os.Readlink(path)
			if err != nil {
				return "", err
			}
			realPath, err = filepath.EvalSymlinks(path)
			if err != nil {
				return "", err
			}
			if !pathWithin(canonicalRoot, realPath) {
				return "", fmt.Errorf("reject package symlink escape: %q resolves to %q", path, realPath)
			}
			marker = "symlink"
		}
		realInfo, err := os.Stat(realPath)
		if err != nil {
			return "", err
		}
		if !realInfo.Mode().IsRegular() {
			return "", fmt.Errorf("unsupported non-regular package entry %q", path)
		}
		_, _ = io.WriteString(hash, marker+"\x00"+name+"\x00"+linkTarget+"\x00")
		file, err := os.Open(realPath)
		if err != nil {
			return "", err
		}
		_, copyErr := io.Copy(hash, file)
		closeErr := file.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		_, _ = io.WriteString(hash, "\x00")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func pathWithin(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
