package execenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/pkg/sandbox"
)

func TestKimiTaskStateUsesPinned029Contract(t *testing.T) {
	sharedHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(sharedHome, "config.toml"), []byte("default_model = 'kimi-code'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	credentials := filepath.Join(sharedHome, "credentials")
	if err := os.Mkdir(credentials, 0o700); err != nil {
		t.Fatal(err)
	}
	sharedCredential := filepath.Join(credentials, "kimi-code.json")
	if err := os.WriteFile(sharedCredential, []byte(`{"access_token":"shared"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	workDir := t.TempDir()
	issueStorage := t.TempDir()
	paths, err := PrepareTaskSandboxPaths(TaskSandboxPathInput{
		RootDir: root, WorkDir: workDir, Provider: "kimi", Profile: "test",
		WorkspaceID: "workspace", AgentID: "agent", IssueID: "issue",
		PersistIssueState: true, IssueStateStorageRoot: issueStorage,
	})
	if err != nil {
		t.Fatal(err)
	}

	state, err := PrepareKimiTaskState(KimiTaskStateInput{
		Paths: paths, SharedHome: mustKimiSharedHome(t, sharedHome), CLIVersion: "0.29.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	issueHome, ok := paths.IssueStateDir()
	if !ok || state.Home != issueHome {
		t.Fatalf("Kimi state home = %q, issue home = %q, present = %v", state.Home, issueHome, ok)
	}
	if len(state.Env) != 1 || state.Env["KIMI_CODE_HOME"] != issueHome {
		t.Fatalf("Kimi state env = %#v", state.Env)
	}
	assertFileContents(t, filepath.Join(issueHome, "config.toml"), "default_model = 'kimi-code'\n")
	localCredential := filepath.Join(issueHome, "credentials", "kimi-code.json")
	assertFileContents(t, localCredential, `{"access_token":"shared"}`)
	if got := fileMode(t, filepath.Join(issueHome, "config.toml")); got != 0o600 {
		t.Fatalf("local config mode = %#o, want 0600", got)
	}
	if got := fileMode(t, localCredential); got != 0o600 {
		t.Fatalf("local credential mode = %#o, want 0600", got)
	}

	// A refresh belongs to the isolated issue home. Re-preparation preserves
	// it and never writes the shared source back.
	if err := os.WriteFile(localCredential, []byte(`{"access_token":"refreshed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareKimiTaskState(KimiTaskStateInput{
		Paths: paths, SharedHome: mustKimiSharedHome(t, sharedHome), CLIVersion: "0.29.2",
	}); err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, localCredential, `{"access_token":"refreshed"}`)
	assertFileContents(t, sharedCredential, `{"access_token":"shared"}`)
}

func TestKimiTaskStateFallsBackToTaskRoot(t *testing.T) {
	paths := mustPrepareTaskSandboxPathsForProvider(t, "kimi")
	state, err := PrepareKimiTaskState(KimiTaskStateInput{
		Paths: paths, SharedHome: mustKimiSharedHome(t, filepath.Join(t.TempDir(), "not-created")), CLIVersion: "0.29.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if state.Home != paths.TaskStateDir() {
		t.Fatalf("Kimi state home = %q, want task root %q", state.Home, paths.TaskStateDir())
	}
	if state.Env["KIMI_CODE_HOME"] != paths.TaskStateDir() {
		t.Fatalf("Kimi state env = %#v", state.Env)
	}
}

func TestKimiTaskStateRejectsUnpinnedVersionAndUnsafeSeed(t *testing.T) {
	for _, version := range []string{"", "Kimi Code CLI", "Kimi Code CLI 0.29.2", "v0.29.2", "0.29.2-rc.1", "0.29.2+local", "0.29.2 trailing", "0.28.9", "0.29.0", "0.29.3", "0.30.0", "1.29.0"} {
		t.Run(strings.ReplaceAll(version, " ", "_"), func(t *testing.T) {
			_, err := PrepareKimiTaskState(KimiTaskStateInput{CLIVersion: version})
			if err == nil || !strings.Contains(err.Error(), "0.29") {
				t.Fatalf("PrepareKimiTaskState(%q) error = %v", version, err)
			}
		})
	}

	t.Run("credential symlink", func(t *testing.T) {
		sharedHome := t.TempDir()
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(sharedHome, "credentials")); err != nil {
			t.Fatal(err)
		}
		_, err := PrepareKimiTaskState(KimiTaskStateInput{
			Paths:      mustPrepareTaskSandboxPathsForProvider(t, "kimi"),
			SharedHome: mustKimiSharedHome(t, sharedHome),
			CLIVersion: "0.29.2",
		})
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("PrepareKimiTaskState() error = %v, want symlink rejection", err)
		}
	})

	t.Run("shared home symlink", func(t *testing.T) {
		sharedParent := t.TempDir()
		sharedHome := filepath.Join(sharedParent, "kimi-home")
		if err := os.Symlink(t.TempDir(), sharedHome); err != nil {
			t.Fatal(err)
		}
		_, err := PrepareKimiTaskState(KimiTaskStateInput{
			Paths:      mustPrepareTaskSandboxPathsForProvider(t, "kimi"),
			SharedHome: mustKimiSharedHome(t, sharedHome),
			CLIVersion: "0.29.2",
		})
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("PrepareKimiTaskState() error = %v, want shared-home symlink rejection", err)
		}
	})

	t.Run("shared home wrong type", func(t *testing.T) {
		sharedHome := filepath.Join(t.TempDir(), "kimi-home")
		if err := os.WriteFile(sharedHome, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := PrepareKimiTaskState(KimiTaskStateInput{
			Paths:      mustPrepareTaskSandboxPathsForProvider(t, "kimi"),
			SharedHome: mustKimiSharedHome(t, sharedHome),
			CLIVersion: "0.29.2",
		})
		if err == nil || !strings.Contains(err.Error(), "not a directory") {
			t.Fatalf("PrepareKimiTaskState() error = %v, want shared-home type rejection", err)
		}
	})

	t.Run("relative missing shared home", func(t *testing.T) {
		_, err := newKimiSharedHome("missing-relative-home", kimiCodeStateEnv)
		if err == nil || !strings.Contains(err.Error(), "absolute path") {
			t.Fatalf("newKimiSharedHome() error = %v, want relative path rejection", err)
		}
	})

	t.Run("shared home overlaps writable workspace", func(t *testing.T) {
		paths := mustPrepareTaskSandboxPathsForProvider(t, "kimi")
		_, err := PrepareKimiTaskState(KimiTaskStateInput{
			Paths:      paths,
			SharedHome: mustKimiSharedHome(t, paths.WorkDir()),
			CLIVersion: "0.29.2",
		})
		if err == nil || !strings.Contains(err.Error(), "outside every SRT writable root") {
			t.Fatalf("PrepareKimiTaskState() overlap error = %v", err)
		}
	})
}

func TestKimiTaskStateAllowsMissingResolvedSharedHomeOnFirstRun(t *testing.T) {
	paths := mustPrepareTaskSandboxPathsForProvider(t, "kimi")
	sharedHome, err := resolveKimiSharedHome(
		func(string) (string, bool) { return "", false },
		func() (string, error) { return t.TempDir(), nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	state, err := PrepareKimiTaskState(KimiTaskStateInput{Paths: paths, SharedHome: sharedHome, CLIVersion: "0.29.2"})
	if err != nil {
		t.Fatal(err)
	}
	if state.Home != paths.TaskStateDir() || state.Env["KIMI_CODE_HOME"] != paths.TaskStateDir() {
		t.Fatalf("Kimi first-run state = %#v", state)
	}
}

func TestResolveKimiSharedHomeUsesOnlyDaemonEnvironment(t *testing.T) {
	defaultHome := t.TempDir()
	override := filepath.Join(t.TempDir(), "daemon-kimi-home")
	agentCustomEnv := map[string]string{"KIMI_CODE_HOME": filepath.Join(t.TempDir(), "agent-controlled")}
	t.Setenv("KIMI_CODE_HOME", override)
	publicResolved, err := ResolveKimiSharedHome()
	if err != nil {
		t.Fatal(err)
	}
	if publicResolved.Path() != override {
		t.Fatalf("ResolveKimiSharedHome() = %q, want daemon override %q", publicResolved.Path(), override)
	}

	resolved, err := resolveKimiSharedHome(
		func(key string) (string, bool) {
			if key != "KIMI_CODE_HOME" {
				t.Fatalf("lookup key = %q", key)
			}
			return override, true
		},
		func() (string, error) { return defaultHome, nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Path() != override || resolved.Path() == agentCustomEnv["KIMI_CODE_HOME"] {
		t.Fatalf("resolved Kimi shared home = %q, daemon override = %q, agent custom = %q", resolved.Path(), override, agentCustomEnv["KIMI_CODE_HOME"])
	}

	resolved, err = resolveKimiSharedHome(
		func(string) (string, bool) { return "", true },
		func() (string, error) { return defaultHome, nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(defaultHome, kimiCodeDefaultHomeDir); resolved.Path() != want {
		t.Fatalf("empty override resolved home = %q, want %q", resolved.Path(), want)
	}
}

func TestResolveKimiSharedHomeFailsClosed(t *testing.T) {
	if _, err := resolveKimiSharedHome(
		func(string) (string, bool) { return "relative-home", true },
		func() (string, error) { return t.TempDir(), nil },
	); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("relative daemon override error = %v", err)
	}
	if _, err := resolveKimiSharedHome(
		func(string) (string, bool) { return "", false },
		func() (string, error) { return "", os.ErrNotExist },
	); err == nil || !strings.Contains(err.Error(), "user home") {
		t.Fatalf("missing user home error = %v", err)
	}
	if _, err := PrepareKimiTaskState(KimiTaskStateInput{
		Paths:      mustPrepareTaskSandboxPathsForProvider(t, "kimi"),
		CLIVersion: "0.29.2",
	}); err == nil || !strings.Contains(err.Error(), "ResolveKimiSharedHome") {
		t.Fatalf("zero shared-home capability error = %v", err)
	}
}

func TestKimiCodeHomeIsManagedEnvironmentKey(t *testing.T) {
	for _, key := range []string{"KIMI_CODE_HOME", "kimi_code_home", " Kimi_Code_Home "} {
		if !IsManagedTaskEnvironmentKey(key) {
			t.Fatalf("IsManagedTaskEnvironmentKey(%q) = false", key)
		}
	}
}

func mustPrepareTaskSandboxPathsForProvider(t *testing.T, provider string) sandbox.TaskPaths {
	t.Helper()
	root := t.TempDir()
	workDir := t.TempDir()
	paths, err := PrepareTaskSandboxPaths(TaskSandboxPathInput{RootDir: root, WorkDir: workDir, Provider: provider})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func mustKimiSharedHome(t *testing.T, path string) KimiSharedHome {
	t.Helper()
	home, err := newKimiSharedHome(path, "test Kimi shared home")
	if err != nil {
		t.Fatal(err)
	}
	return home
}
