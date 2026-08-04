package srt

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	if installation.NodeSHA256 == "" || installation.PackageSHA256 == "" {
		t.Fatalf("installation identity is incomplete: %#v", installation)
	}
	if err := installation.Revalidate(); err != nil {
		t.Fatalf("Revalidate() error = %v", err)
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
	for _, dir := range []string{filepath.Join(root, "dist"), filepath.Join(root, "vendor", "seccomp")} {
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
	for name, contents := range files {
		path := filepath.Join(root, name)
		mode := os.FileMode(0o644)
		if filepath.Base(path) == "cli.js" {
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
