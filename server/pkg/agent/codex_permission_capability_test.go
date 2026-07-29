package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func writeSupportedCodexCapabilitySchema(t *testing.T, root string) {
	t.Helper()
	write := func(relative string, value any) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	definitions := map[string]any{
		"ApprovalsReviewer": map[string]any{"type": "string", "enum": []string{"user", "auto_review"}},
		"AskForApproval": map[string]any{
			"oneOf": []any{
				map[string]any{
					"type": "object", "required": []string{"granular"}, "properties": map[string]any{
						"granular": map[string]any{"type": "object", "properties": map[string]any{
							"sandbox_approval":    map[string]any{"type": "boolean"},
							"rules":               map[string]any{"type": "boolean"},
							"mcp_elicitations":    map[string]any{"type": "boolean"},
							"request_permissions": map[string]any{"type": "boolean"},
							"skill_approval":      map[string]any{"type": "boolean"},
						}},
					},
				},
			},
		},
		"ActivePermissionProfile": map[string]any{"type": "object"},
		"SandboxPolicy":           map[string]any{"type": "object"},
	}
	for _, spec := range codexThreadCapabilitySchemas {
		properties := map[string]any{
			"approvalPolicy":        map[string]any{"$ref": "#/definitions/AskForApproval"},
			"approvalsReviewer":     map[string]any{"$ref": "#/definitions/ApprovalsReviewer"},
			"permissions":           map[string]any{"type": []string{"string", "null"}},
			"runtimeWorkspaceRoots": map[string]any{"type": "array"},
		}
		doc := map[string]any{"type": "object", "properties": properties, "definitions": definitions}
		if spec.response {
			delete(properties, "permissions")
			properties["activePermissionProfile"] = map[string]any{"$ref": "#/definitions/ActivePermissionProfile"}
			properties["sandbox"] = map[string]any{"$ref": "#/definitions/SandboxPolicy"}
			properties["thread"] = map[string]any{"type": "object"}
			doc["required"] = []string{"approvalPolicy", "approvalsReviewer", "sandbox", "thread"}
		}
		write(spec.path, doc)
	}
	for relative, methods := range codexMethodCapabilitySchemas {
		variants := make([]any, 0, len(methods))
		for _, method := range methods {
			variants = append(variants, map[string]any{
				"type": "object", "required": []string{"method", "params"}, "properties": map[string]any{
					"method": map[string]any{"type": "string", "enum": []string{method}},
					"params": map[string]any{"$ref": "#/definitions/Params"},
				},
			})
		}
		write(relative, map[string]any{"oneOf": variants})
	}
	write("CommandExecutionRequestApprovalResponse.json", map[string]any{
		"type": "object", "required": []string{"decision"}, "properties": map[string]any{"decision": map[string]any{"$ref": "#/definitions/CommandExecutionApprovalDecision"}},
		"definitions": map[string]any{"CommandExecutionApprovalDecision": map[string]any{"oneOf": []any{map[string]any{"type": "string", "enum": []string{"decline"}}}}},
	})
	write("FileChangeRequestApprovalResponse.json", map[string]any{
		"type": "object", "required": []string{"decision"}, "properties": map[string]any{"decision": map[string]any{"$ref": "#/definitions/FileChangeApprovalDecision"}},
		"definitions": map[string]any{"FileChangeApprovalDecision": map[string]any{"oneOf": []any{map[string]any{"type": "string", "enum": []string{"decline"}}}}},
	})
	write("McpServerElicitationRequestResponse.json", map[string]any{
		"type": "object", "required": []string{"action"}, "properties": map[string]any{"action": map[string]any{"$ref": "#/definitions/McpServerElicitationAction"}},
		"definitions": map[string]any{"McpServerElicitationAction": map[string]any{"type": "string", "enum": []string{"decline"}}},
	})
	write("PermissionsRequestApprovalResponse.json", map[string]any{
		"type": "object", "required": []string{"permissions"}, "properties": map[string]any{
			"permissions": map[string]any{"type": "object"}, "scope": map[string]any{"type": "string"},
		},
	})
}

func TestValidateCodexPermissionCapabilitySchema(t *testing.T) {
	t.Run("supported", func(t *testing.T) {
		root := t.TempDir()
		writeSupportedCodexCapabilitySchema(t, root)
		if err := validateCodexPermissionCapabilitySchema(root); err != nil {
			t.Fatalf("supported schema rejected: %v", err)
		}
	})

	t.Run("unsupported", func(t *testing.T) {
		root := t.TempDir()
		writeSupportedCodexCapabilitySchema(t, root)
		if err := os.Remove(filepath.Join(root, "v2", "TurnStartParams.json")); err != nil {
			t.Fatal(err)
		}
		if err := validateCodexPermissionCapabilitySchema(root); err == nil || !strings.Contains(err.Error(), "TurnStartParams") {
			t.Fatalf("unsupported schema error = %v", err)
		}
	})

	t.Run("unparseable", func(t *testing.T) {
		root := t.TempDir()
		writeSupportedCodexCapabilitySchema(t, root)
		path := filepath.Join(root, "ClientRequest.json")
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := validateCodexPermissionCapabilitySchema(root); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
			t.Fatalf("unparseable schema error = %v", err)
		}
	})

	t.Run("tokens outside protocol shape do not prove support", func(t *testing.T) {
		root := t.TempDir()
		writeSupportedCodexCapabilitySchema(t, root)
		path := filepath.Join(root, "ClientRequest.json")
		if err := os.WriteFile(path, []byte(`{"type":"object","description":"permissionProfile/list"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := validateCodexPermissionCapabilitySchema(root); err == nil || !strings.Contains(err.Error(), "reachable") {
			t.Fatalf("token-only schema error = %v", err)
		}
	})
}

func TestProbeCodexPermissionProfileCapability(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	taskTemp := filepath.Join(root, "temp")
	for _, dir := range []string{workspace, taskTemp} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	executable := filepath.Join(root, "codex-test")
	if err := os.WriteFile(executable, []byte("fake-codex-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	resolvedExecutable, err := filepath.EvalSymlinks(executable)
	if err != nil {
		t.Fatal(err)
	}
	resolvedWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}

	var calls [][]string
	runner := func(_ context.Context, gotExec, gotCWD string, env map[string]string, args ...string) ([]byte, error) {
		if gotExec != resolvedExecutable || gotCWD != resolvedWorkspace || env["CODEX_HOME"] != "/task/codex-home" {
			t.Fatalf("runner identity/cwd/env = %q %q %#v", gotExec, gotCWD, env)
		}
		calls = append(calls, append([]string(nil), args...))
		switch args[0] {
		case "--version":
			return []byte("codex-cli test\n"), nil
		case "app-server":
			for i := range args {
				if args[i] == "--out" && i+1 < len(args) {
					writeSupportedCodexCapabilitySchema(t, args[i+1])
					return nil, nil
				}
			}
			t.Fatal("schema command omitted --out")
		case "sandbox":
			return nil, nil
		}
		return nil, errors.New("unexpected command")
	}

	capability, err := probeCodexPermissionProfileCapability(context.Background(), Config{
		ExecutablePath: executable,
		Env:            map[string]string{"CODEX_HOME": "/task/codex-home"},
	}, workspace, taskTemp, "multica-task-test", "darwin", runner)
	if err != nil {
		t.Fatalf("capability probe failed: %v", err)
	}
	if capability.ExecutablePath != resolvedExecutable || capability.Version != "codex-cli test" || len(capability.SHA256) != 64 {
		t.Fatalf("capability = %+v", capability)
	}
	wantCalls := [][]string{
		{"--version"},
		{"app-server", "generate-json-schema", "--experimental", "--out", calls[1][4]},
		{"sandbox", "-C", resolvedWorkspace, "-P", "multica-task-test", "--", "/usr/bin/true"},
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("calls = %#v, want %#v", calls, wantCalls)
	}
}

func TestProbeCodexPermissionProfileCapabilityFailsClosed(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	taskTemp := filepath.Join(root, "temp")
	for _, dir := range []string{workspace, taskTemp} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	executable := filepath.Join(root, "codex-test")
	if err := os.WriteFile(executable, []byte("fake-codex-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := func(_ context.Context, _, _ string, _ map[string]string, args ...string) ([]byte, error) {
		if args[0] == "--version" {
			return []byte("codex-cli test"), nil
		}
		return []byte("token=secret-value probe failed"), errors.New("exit status 23")
	}
	_, err := probeCodexPermissionProfileCapability(context.Background(), Config{ExecutablePath: executable}, workspace, taskTemp, "multica-task-test", "darwin", runner)
	if err == nil || !strings.Contains(err.Error(), "protocol schema") || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("probe failure = %v", err)
	}

	_, err = probeCodexPermissionProfileCapability(context.Background(), Config{ExecutablePath: executable}, workspace, taskTemp, "multica-task-test", "linux", runner)
	if err == nil || !strings.Contains(err.Error(), "requires macOS") {
		t.Fatalf("non-darwin failure = %v", err)
	}
}

func TestVerifyCodexExecutableIdentityFailsClosedOnDrift(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "codex-test")
	if err := os.WriteFile(executable, []byte("binary-a"), 0o700); err != nil {
		t.Fatal(err)
	}
	digest, err := sha256File(executable)
	if err != nil {
		t.Fatal(err)
	}
	expectedResolved, err := filepath.EvalSymlinks(executable)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := verifyCodexExecutableIdentity(executable, executable, digest)
	if err != nil || resolved != expectedResolved {
		t.Fatalf("verified identity = %q, %v", resolved, err)
	}
	if err := os.WriteFile(executable, []byte("binary-b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyCodexExecutableIdentity(executable, executable, digest); err == nil || !strings.Contains(err.Error(), "digest changed") {
		t.Fatalf("digest drift error = %v", err)
	}
	if _, err := verifyCodexExecutableIdentity(executable, "", ""); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("missing identity error = %v", err)
	}
}

func TestCompactCodexCapabilityOutputPreservesUTF8(t *testing.T) {
	got := compactCodexCapabilityOutput(strings.Repeat("a", 511) + "界")
	if !utf8.ValidString(got) {
		t.Fatalf("capability diagnostic is not valid UTF-8: %q", got)
	}
}
