package srt

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestResolverAcceptsSupportedNPMSymlinkLayout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}

	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("repository test environment does not provide Node.js")
	}

	binDir := t.TempDir()
	packageRoot := filepath.Join(t.TempDir(), "lib", "node_modules", "@anthropic-ai", "sandbox-runtime")
	mustWriteSupportedPackage(t, packageRoot)
	mustSymlink(t, nodePath, filepath.Join(binDir, "node"))
	mustSymlink(t, filepath.Join(packageRoot, "dist", "cli.js"), filepath.Join(binDir, "srt"))
	mustWriteFakePlatformDependencies(t, binDir)

	installation, err := NewInstallationResolver().Resolve(context.Background(), binDir)
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}

	canonicalRoot, err := filepath.EvalSymlinks(packageRoot)
	if err != nil {
		t.Fatal(err)
	}
	if installation.PackageRoot != canonicalRoot {
		t.Fatalf("PackageRoot = %q, want %q", installation.PackageRoot, canonicalRoot)
	}
	if installation.Version != SupportedVersion {
		t.Fatalf("Version = %q, want %q", installation.Version, SupportedVersion)
	}
	canonicalBin, err := filepath.EvalSymlinks(binDir)
	if err != nil {
		t.Fatal(err)
	}
	if installation.DaemonPath != canonicalBin {
		t.Fatalf("DaemonPath = %q, want canonical %q", installation.DaemonPath, canonicalBin)
	}
	if installation.NodeSHA256 == "" || installation.PackageSHA256 == "" ||
		len(installation.Dependencies) != len(platformDependencyPaths(runtime.GOOS)) {
		t.Fatalf("installation identity is incomplete: %#v", installation)
	}
	for name, identity := range installation.Dependencies {
		if identity.Path == "" || identity.SHA256 == "" {
			t.Fatalf("dependency %q identity is incomplete: %#v", name, identity)
		}
	}
	if err := installation.Revalidate(); err != nil {
		t.Fatalf("Revalidate() error = %v", err)
	}
}

func TestResolverCanonicalizesRelativeAndEmptyDaemonPATHEntries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("repository test environment does not provide Node.js")
	}
	binDir := t.TempDir()
	packageRoot := filepath.Join(t.TempDir(), "lib", "node_modules", "@anthropic-ai", "sandbox-runtime")
	mustWriteSupportedPackage(t, packageRoot)
	mustSymlink(t, nodePath, filepath.Join(binDir, "node"))
	mustSymlink(t, filepath.Join(packageRoot, "dist", "cli.js"), filepath.Join(binDir, "srt"))
	mustWriteFakePlatformDependencies(t, binDir)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relativeBin, err := filepath.Rel(cwd, binDir)
	if err != nil {
		t.Fatal(err)
	}
	pathEnv := string(os.PathListSeparator) + string(os.PathListSeparator) + relativeBin
	installation, err := NewInstallationResolver().Resolve(context.Background(), pathEnv)
	if err != nil {
		t.Fatal(err)
	}
	canonicalCWD, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	canonicalBin, err := filepath.EvalSymlinks(binDir)
	if err != nil {
		t.Fatal(err)
	}
	entries := filepath.SplitList(installation.DaemonPath)
	if len(entries) != 2 || entries[0] != canonicalCWD || entries[1] != canonicalBin {
		t.Fatalf("normalized DaemonPath = %#v, want [%q %q]", entries, canonicalCWD, canonicalBin)
	}
	for _, entry := range entries {
		if !filepath.IsAbs(entry) {
			t.Fatalf("normalized DaemonPath retained relative entry %q", entry)
		}
	}
}

func TestValidateSupportedPlatformUsesAllowlist(t *testing.T) {
	for _, supported := range []string{"darwin", "linux"} {
		if err := validateSupportedPlatform(supported); err != nil {
			t.Fatalf("validateSupportedPlatform(%q) = %v", supported, err)
		}
	}
	for _, unsupported := range []string{"windows", "freebsd", "plan9"} {
		if err := validateSupportedPlatform(unsupported); err == nil || !strings.Contains(err.Error(), unsupported) {
			t.Fatalf("validateSupportedPlatform(%q) = %v", unsupported, err)
		}
	}
}

func TestPlatformDependencySurfacePinsHostBoundaryExecutables(t *testing.T) {
	for _, test := range []struct {
		goos  string
		names []string
	}{
		{goos: "darwin", names: []string{"outer-shell", "which", "rg", "env", "sandbox-exec"}},
		{goos: "linux", names: []string{"outer-shell", "which", "rg", "bwrap", "socat"}},
	} {
		dependencies := platformDependencyPaths(test.goos)
		for _, name := range test.names {
			if _, ok := dependencies[name]; !ok {
				t.Fatalf("platformDependencyPaths(%q) omitted host executable %q", test.goos, name)
			}
		}
	}
}

func TestLinuxSeccompArchitectureUsesExplicitAllowlist(t *testing.T) {
	for goarch, want := range map[string]string{"amd64": "x64", "arm64": "arm64"} {
		got, supported := linuxSeccompArchitecture(goarch)
		if !supported || got != want {
			t.Fatalf("linuxSeccompArchitecture(%q) = %q, %v; want %q, true", goarch, got, supported, want)
		}
	}
	for _, goarch := range []string{"386", "riscv64", "ppc64le"} {
		if got, supported := linuxSeccompArchitecture(goarch); supported || got != "" {
			t.Fatalf("linuxSeccompArchitecture(%q) = %q, %v; want unsupported", goarch, got, supported)
		}
	}
}

func TestResolverRejectsMissingLinuxSeccompAssetBeforeModuleProbe(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux package asset contract")
	}
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("repository test environment does not provide Node.js")
	}
	binDir := t.TempDir()
	packageRoot := filepath.Join(t.TempDir(), "lib", "node_modules", "@anthropic-ai", "sandbox-runtime")
	mustWriteSupportedPackage(t, packageRoot)
	architecture, _ := linuxSeccompArchitecture(runtime.GOARCH)
	asset := filepath.Join(packageRoot, "vendor", "seccomp", architecture, "apply-seccomp")
	if err := os.Remove(asset); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, nodePath, filepath.Join(binDir, "node"))
	mustSymlink(t, filepath.Join(packageRoot, "dist", "cli.js"), filepath.Join(binDir, "srt"))
	mustWriteFakePlatformDependencies(t, binDir)
	_, err = NewInstallationResolver().Resolve(context.Background(), binDir)
	if err == nil || !strings.Contains(err.Error(), "requires packaged Linux seccomp asset") {
		t.Fatalf("Resolve() error = %v, want packaged seccomp asset failure", err)
	}
}

func TestInstallationRevalidateRejectsPackageIdentityDrift(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}

	installation := mustResolveFakeBridgePackage(t)
	modulePath := filepath.Join(installation.PackageRoot, "dist", "index.js")
	file, err := os.OpenFile(modulePath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("\n// drift\n"); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	err = installation.Revalidate()
	if err == nil || !strings.Contains(err.Error(), "package identity drift") {
		t.Fatalf("Revalidate() error = %v, want package identity drift", err)
	}
}

func TestModuleProbeUsesResolvedDaemonPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("repository test environment does not provide Node.js")
	}
	probePath := t.TempDir()
	modulePath := filepath.Join(t.TempDir(), "index.mjs")
	module := `
export const SandboxManager = {
  initialize: async () => {},
  wrapWithSandboxArgv: async () => ({argv: [], env: {}}),
  checkDependencies: () => process.env.PATH === ` + strconv.Quote(probePath) + `
    ? {errors: [], warnings: []}
    : {errors: ['unexpected probe PATH'], warnings: []},
  cleanupAfterCommand: () => {},
  reset: async () => {},
};
export const SandboxRuntimeConfigSchema = {parse: (value) => value};
`
	if err := os.WriteFile(modulePath, []byte(module), 0o600); err != nil {
		t.Fatal(err)
	}
	moduleURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(modulePath)}).String()
	if err := probeModule(context.Background(), nodePath, moduleURL, probePath); err != nil {
		t.Fatal(err)
	}
}

func TestNodeVersionProbeEnvironmentAndFailuresDoNotDiscloseDaemonState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}

	const (
		secretName  = "MULTICA_SRT_NODE_PROBE_CANARY"
		secretValue = "tok_node_probe_canary"
		queryCanary = "query_node_probe_canary"
		pathCanary  = "/arbitrary/private/node-probe-canary.txt"
	)
	t.Setenv(secretName, secretValue)
	binDir := t.TempDir()
	nodePath := filepath.Join(binDir, "node")

	script := "#!/bin/sh\n" +
		"if [ -n \"$" + secretName + "\" ]; then exit 90; fi\n" +
		"printf 'v20.11.0\\n'\n"
	if err := os.WriteFile(nodePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateNodeVersion(context.Background(), nodePath, binDir); err != nil {
		t.Fatalf("strict version probe rejected: %v", err)
	}

	script = "#!/bin/sh\n" +
		"printf 'prompt=do-not-disclose token=" + secretValue + " https://example.test/api?secret=" + queryCanary + " " + pathCanary + "\\n' >&2\n" +
		"exit 42\n"
	if err := os.WriteFile(nodePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	err := validateNodeVersion(context.Background(), nodePath, binDir)
	if err == nil || !strings.Contains(err.Error(), "exited unsuccessfully") {
		t.Fatalf("version probe error = %v, want stable exit class", err)
	}
	for _, disclosed := range []string{"do-not-disclose", secretValue, queryCanary, pathCanary} {
		if strings.Contains(err.Error(), disclosed) {
			t.Errorf("version probe error disclosed %q: %q", disclosed, err)
		}
	}
}

func TestModuleProbeEnvironmentAndFailuresDoNotDiscloseDaemonState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("repository test environment does not provide Node.js")
	}

	const (
		secretName  = "MULTICA_SRT_PROBE_CANARY"
		secretValue = "tok_probe_canary"
		queryCanary = "query_probe_canary"
		pathCanary  = "/arbitrary/private/probe-canary.txt"
	)
	t.Setenv(secretName, secretValue)
	probePath := t.TempDir()

	writeModule := func(t *testing.T, body string) string {
		t.Helper()
		modulePath := filepath.Join(t.TempDir(), "index.mjs")
		if err := os.WriteFile(modulePath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return (&url.URL{Scheme: "file", Path: filepath.ToSlash(modulePath)}).String()
	}

	t.Run("strict environment allowlist", func(t *testing.T) {
		moduleURL := writeModule(t, `
export const SandboxManager = {
  initialize: async () => {},
  wrapWithSandboxArgv: async () => ({argv: [], env: {}}),
  checkDependencies: () => process.env.MULTICA_SRT_PROBE_CANARY
    ? {errors: ['daemon environment leaked'], warnings: []}
    : {errors: [], warnings: []},
  cleanupAfterCommand: () => {},
  reset: async () => {},
};
export const SandboxRuntimeConfigSchema = {parse: (value) => value};
`)
		if err := probeModule(context.Background(), nodePath, moduleURL, probePath); err != nil {
			t.Fatal(err)
		}
	})

	for _, test := range []struct {
		name string
		body string
	}{
		{
			name: "stderr",
			body: `
process.stderr.write('prompt=do-not-disclose token=` + secretValue + ` https://example.test/api?secret=` + queryCanary + ` ` + pathCanary + `');
throw new Error('probe failed');
`,
		},
		{
			name: "dependency detail",
			body: `
export const SandboxManager = {
  initialize: async () => {},
  wrapWithSandboxArgv: async () => ({argv: [], env: {}}),
  checkDependencies: () => ({errors: ['prompt=do-not-disclose token=` + secretValue + ` https://example.test/api?secret=` + queryCanary + ` ` + pathCanary + `'], warnings: []}),
  cleanupAfterCommand: () => {},
  reset: async () => {},
};
export const SandboxRuntimeConfigSchema = {parse: (value) => value};
`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := probeModule(context.Background(), nodePath, writeModule(t, test.body), probePath)
			if err == nil {
				t.Fatal("probeModule() unexpectedly succeeded")
			}
			for _, disclosed := range []string{"do-not-disclose", secretValue, queryCanary, pathCanary} {
				if strings.Contains(err.Error(), disclosed) {
					t.Errorf("probe error disclosed %q: %q", disclosed, err)
				}
			}
		})
	}
}

func TestInstallationRevalidateRejectsNodeIdentityDrift(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	realNode, err := exec.LookPath("node")
	if err != nil {
		t.Skip("repository test environment does not provide Node.js")
	}
	binDir := t.TempDir()
	packageRoot := filepath.Join(t.TempDir(), "lib", "node_modules", "@anthropic-ai", "sandbox-runtime")
	mustWriteSupportedPackage(t, packageRoot)
	nodePath := filepath.Join(binDir, "node")
	shim := "#!/bin/sh\nexec \"" + strings.ReplaceAll(realNode, "\"", "\\\"") + "\" \"$@\"\n"
	if err := os.WriteFile(nodePath, []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, filepath.Join(packageRoot, "dist", "cli.js"), filepath.Join(binDir, "srt"))
	mustWriteFakePlatformDependencies(t, binDir)
	installation, err := NewInstallationResolver().Resolve(context.Background(), binDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nodePath, []byte(shim+"# drift\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err = installation.Revalidate()
	if err == nil || !strings.Contains(err.Error(), "Node.js identity drift") {
		t.Fatalf("Revalidate() error = %v, want Node.js identity drift", err)
	}
}

func TestInstallationRevalidateRejectsDaemonPATHDrift(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	installation := mustResolveFakeBridgePackage(t)
	installation.DaemonPath = "." + string(os.PathListSeparator) + installation.DaemonPath
	err := installation.Revalidate()
	if err == nil || !strings.Contains(err.Error(), "daemon PATH identity drifted") {
		t.Fatalf("Revalidate() error = %v, want daemon PATH identity drift", err)
	}
}

func TestInstallationRevalidateRejectsPlatformDependencyDrift(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	installation := mustResolveFakeBridgePackage(t)
	var dependencyPath string
	for _, identity := range installation.Dependencies {
		if strings.Contains(identity.Path, installation.DaemonPath) {
			dependencyPath = identity.Path
			break
		}
	}
	if dependencyPath == "" {
		t.Fatal("fixture has no mutable daemon PATH dependency")
	}
	file, err := os.OpenFile(dependencyPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("# drift\n"); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	err = installation.Revalidate()
	if err == nil || !strings.Contains(err.Error(), "platform dependency identity drifted") {
		t.Fatalf("Revalidate() error = %v, want platform dependency identity drift", err)
	}
}

func TestResolverRejectsUnsupportedInstallationsActionably(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	realNode, err := exec.LookPath("node")
	if err != nil {
		t.Skip("repository test environment does not provide Node.js")
	}

	tests := []struct {
		name    string
		mutate  func(t *testing.T, binDir, packageRoot string)
		wantErr string
	}{
		{
			name: "missing node",
			mutate: func(t *testing.T, binDir, _ string) {
				t.Helper()
				if err := os.Remove(filepath.Join(binDir, "node")); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "requires Node.js >=20.11",
		},
		{
			name: "old node",
			mutate: func(t *testing.T, binDir, _ string) {
				t.Helper()
				path := filepath.Join(binDir, "node")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'v20.10.0\\n'\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "is too old",
		},
		{
			name: "missing srt",
			mutate: func(t *testing.T, binDir, _ string) {
				t.Helper()
				if err := os.Remove(filepath.Join(binDir, "srt")); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "requires @anthropic-ai/sandbox-runtime@0.0.67",
		},
		{
			name: "broken srt symlink",
			mutate: func(t *testing.T, binDir, _ string) {
				t.Helper()
				path := filepath.Join(binDir, "srt")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				mustSymlink(t, filepath.Join(binDir, "missing-cli.js"), path)
			},
			wantErr: "executable \"srt\" not found",
		},
		{
			name: "wrong package name",
			mutate: func(t *testing.T, _ string, packageRoot string) {
				t.Helper()
				replaceManifestText(t, packageRoot, packageName, "@example/not-srt")
			},
			wantErr: "name is \"@example/not-srt\"",
		},
		{
			name: "wrong package version",
			mutate: func(t *testing.T, _ string, packageRoot string) {
				t.Helper()
				replaceManifestText(t, packageRoot, SupportedVersion, "0.0.68")
			},
			wantErr: "unsupported srt package version \"0.0.68\"",
		},
		{
			name: "missing named export",
			mutate: func(t *testing.T, _ string, packageRoot string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(packageRoot, "dist", "index.js"), []byte("export const nope = true;\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "does not export the required SandboxManager API",
		},
		{
			name: "unreadable package manifest",
			mutate: func(t *testing.T, _ string, packageRoot string) {
				t.Helper()
				path := filepath.Join(packageRoot, "package.json")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "read srt package manifest",
		},
		{
			name: "module symlink escape",
			mutate: func(t *testing.T, _ string, packageRoot string) {
				t.Helper()
				modulePath := filepath.Join(packageRoot, "dist", "index.js")
				outside := filepath.Join(t.TempDir(), "index.js")
				if err := os.WriteFile(outside, []byte("export const nope = true;\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(modulePath); err != nil {
					t.Fatal(err)
				}
				mustSymlink(t, outside, modulePath)
			},
			wantErr: "reject package symlink escape",
		},
		{
			name: "package surface symlink escape",
			mutate: func(t *testing.T, _ string, packageRoot string) {
				t.Helper()
				outside := filepath.Join(t.TempDir(), "outside")
				if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				mustSymlink(t, outside, filepath.Join(packageRoot, "vendor", "escape"))
			},
			wantErr: "reject package symlink escape",
		},
		{
			name: "ambiguous wrapper layout",
			mutate: func(t *testing.T, binDir, packageRoot string) {
				t.Helper()
				wrapper := filepath.Join(packageRoot, "wrapper.js")
				if err := os.WriteFile(wrapper, []byte("#!/usr/bin/env node\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(binDir, "srt")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				mustSymlink(t, wrapper, path)
			},
			wantErr: "unsupported srt layout",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			binDir := t.TempDir()
			packageRoot := filepath.Join(t.TempDir(), "lib", "node_modules", "@anthropic-ai", "sandbox-runtime")
			mustWriteSupportedPackage(t, packageRoot)
			mustSymlink(t, realNode, filepath.Join(binDir, "node"))
			mustSymlink(t, filepath.Join(packageRoot, "dist", "cli.js"), filepath.Join(binDir, "srt"))
			mustWriteFakePlatformDependencies(t, binDir)
			test.mutate(t, binDir, packageRoot)

			_, err := NewInstallationResolver().Resolve(context.Background(), binDir)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Resolve() error = %v, want substring %q", err, test.wantErr)
			}
		})
	}
}

func replaceManifestText(t *testing.T, packageRoot, old, replacement string) {
	t.Helper()
	path := filepath.Join(packageRoot, "package.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), old, replacement, 1)
	if updated == string(data) {
		t.Fatalf("manifest fixture does not contain %q", old)
	}
	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustWriteSupportedPackage(t *testing.T, root string) {
	t.Helper()
	directories := []string{filepath.Join(root, "dist"), filepath.Join(root, "vendor", "seccomp")}
	if runtime.GOOS == "linux" {
		architecture, _ := linuxSeccompArchitecture(runtime.GOARCH)
		directories = append(directories, filepath.Join(root, "vendor", "seccomp", architecture))
	}
	for _, dir := range directories {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"package.json": `{
  "name": "@anthropic-ai/sandbox-runtime",
  "version": "0.0.67",
  "type": "module",
  "main": "./dist/index.js",
  "bin": {"srt": "dist/cli.js"},
  "engines": {"node": ">=20.11.0"}
}`,
		filepath.Join("dist", "cli.js"): "#!/usr/bin/env node\n",
		filepath.Join("dist", "index.js"): `export const SandboxManager = {
  initialize: async () => {},
  wrapWithSandboxArgv: async () => ({argv: [], env: {}}),
  checkDependencies: () => ({errors: [], warnings: []}),
  cleanupAfterCommand: () => {},
  reset: async () => {},
};
export const SandboxRuntimeConfigSchema = {parse: (value) => value};
`,
		filepath.Join("vendor", "seccomp", "fixture.txt"): "fixture\n",
	}
	if runtime.GOOS == "linux" {
		architecture, _ := linuxSeccompArchitecture(runtime.GOARCH)
		files[filepath.Join("vendor", "seccomp", architecture, "apply-seccomp")] = "#!/bin/sh\nexit 0\n"
	}
	for name, contents := range files {
		path := filepath.Join(root, name)
		mode := os.FileMode(0o644)
		if filepath.Base(path) == "cli.js" || filepath.Base(path) == "apply-seccomp" {
			mode = 0o755
		}
		if err := os.WriteFile(path, []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
}

func mustSymlink(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		t.Fatal(err)
	}
}

func mustWriteFakePlatformDependencies(t *testing.T, binDir string) {
	t.Helper()
	for name, fixedPath := range platformDependencyPaths(runtime.GOOS) {
		if fixedPath != "" {
			continue
		}
		path := filepath.Join(binDir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}
