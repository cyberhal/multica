package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func newTestCodexPermissionPolicy(t *testing.T) *CodexPermissionPolicy {
	t.Helper()
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	home := filepath.Join(root, "home")
	temp := filepath.Join(root, "temp")
	for _, path := range []string{workspace, home, temp} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	policy, err := NewCodexPermissionPolicy("multica-task-test", workspace, []string{home, temp})
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func testCodexPermissionRuntimePolicy(t *testing.T, policy *CodexPermissionPolicy) CodexRuntimePolicy {
	t.Helper()
	runtimePolicy, err := NewCodexPermissionProfileRuntimePolicy(policy)
	if err != nil {
		t.Fatal(err)
	}
	return runtimePolicy
}

func managedThreadResponse(t *testing.T, policy *CodexPermissionPolicy, mutate func(map[string]any)) json.RawMessage {
	t.Helper()
	roots := policy.WritableRoots()
	response := map[string]any{
		"thread":                  map[string]any{"id": "thr-managed"},
		"activePermissionProfile": map[string]any{"id": policy.ProfileID(), "extends": codexManagedProfileParent},
		"approvalPolicy":          codexManagedApprovalPolicy(),
		"approvalsReviewer":       codexManagedReviewer,
		"runtimeWorkspaceRoots":   []string{policy.WorkspaceRoot()},
		"sandbox":                 map[string]any{"type": "workspaceWrite", "writableRoots": []string{roots[1], roots[0]}, "networkAccess": true, "excludeTmpdirEnvVar": false, "excludeSlashTmp": true},
	}
	if mutate != nil {
		mutate(response)
	}
	data, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestNewCodexPermissionPolicyIsImmutableAndBounded(t *testing.T) {
	policy := newTestCodexPermissionPolicy(t)
	roots := policy.WritableRoots()
	roots[0] = "/changed"
	if policy.WritableRoots()[0] == "/changed" {
		t.Fatal("writable roots getter exposed mutable policy state")
	}
	if _, err := NewCodexPermissionPolicy(":workspace", policy.WorkspaceRoot(), policy.WritableRoots()); err == nil {
		t.Fatal("built-in/non-daemon profile id must be rejected")
	}
	if _, err := NewCodexPermissionPolicy("multica-task-test", policy.WorkspaceRoot(), policy.WritableRoots()[:1]); err == nil {
		t.Fatal("policy without exact HOME+temp roots must be rejected")
	}
}

func TestCodexManagedArgsRejectSecurityNamespace(t *testing.T) {
	blocked := [][]string{
		{"--profile", "unsafe"}, {"'-p'", "'unsafe'"}, {"-punsafe"},
		{"--sandbox=danger-full-access"}, {"-sworkspace-write"}, {"--dangerously-bypass-approvals-and-sandbox"},
		{"--dangerously-skip-permissions"}, {"--full-auto"}, {"'--yolo'"}, {"--add-dir", "/tmp"}, {"--ask-for-approval=never"}, {"-anever"}, {"--permission-profile", "other"},
		{"-c", "default_permissions='other'"}, {"--config=permissions.other.network.enabled=true"},
		{"-cprofiles.dev.approval_policy='never'"}, {"-c", `"approval_policy"="never"`},
		{"--enable", "network_proxy"}, {"--disable=network-proxy"}, {"-c", "features.network_proxy=false"},
		{"-c", "features={ network_proxy = false }"}, {"-c", "projects.'/repo'.trust_level='trusted'"},
		{"-c", "sandbox='danger-full-access'"}, {"-c", "windows.sandbox='elevated'"},
		{"-c", "profile='unsafe'"}, {"-c", "permission_profile='unsafe'"},
	}
	for _, args := range blocked {
		args := args
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			if _, err := buildCodexManagedArgs(ExecOptions{CustomArgs: args}, slog.Default()); err == nil {
				t.Fatalf("security args unexpectedly accepted: %q", args)
			}
		})
	}
	got, err := buildCodexManagedArgs(ExecOptions{CustomArgs: []string{"-c", `model="o3"`, "--enable", "fast_mode"}}, slog.Default())
	if err != nil {
		t.Fatalf("benign args rejected: %v", err)
	}
	want := []string{"app-server", "--listen", "stdio://", "--strict-config", "-c", `model="o3"`, "--enable", "fast_mode"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("managed args = %q, want %q", got, want)
	}
}

func TestValidateCodexManagedThreadResponse(t *testing.T) {
	policy := newTestCodexPermissionPolicy(t)
	tests := map[string]func(map[string]any){
		"profile": func(r map[string]any) {
			r["activePermissionProfile"] = map[string]any{"id": ":workspace", "extends": ":workspace"}
		},
		"reviewer":  func(r map[string]any) { r["approvalsReviewer"] = "user" },
		"approval":  func(r map[string]any) { r["approvalPolicy"] = "never" },
		"workspace": func(r map[string]any) { r["runtimeWorkspaceRoots"] = []string{} },
		"danger":    func(r map[string]any) { r["sandbox"] = map[string]any{"type": "dangerFullAccess"} },
		"extra root": func(r map[string]any) {
			r["sandbox"].(map[string]any)["writableRoots"] = append(policy.WritableRoots(), filepath.Dir(policy.WorkspaceRoot()))
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := validateCodexManagedThreadResponse(managedThreadResponse(t, policy, mutate), policy); err == nil {
				t.Fatal("mismatched effective policy accepted")
			}
		})
	}
}

func TestValidateCodexManagedThreadResponseAcceptsAdditionalWritableRoots(t *testing.T) {
	policy := newTestCodexPermissionPolicy(t)
	id, err := validateCodexManagedThreadResponse(managedThreadResponse(t, policy, nil), policy)
	if err != nil || id != "thr-managed" {
		t.Fatalf("valid Codex workspace-write projection rejected: id=%q err=%v", id, err)
	}
}

func TestCodexManagedStartCallbackOnlyAfterProvenance(t *testing.T) {
	policy := newTestCodexPermissionPolicy(t)
	for _, tc := range []struct {
		name     string
		mismatch bool
	}{{"valid", false}, {"mismatch", true}} {
		t.Run(tc.name, func(t *testing.T) {
			c, fs, _ := newTestCodexClient(t)
			response := managedThreadResponse(t, policy, func(r map[string]any) {
				if tc.mismatch {
					r["approvalsReviewer"] = "user"
				}
			})
			wait := drainRPCScript(t, c, fs, []rpcResponse{{method: "thread/start", result: response, assertFn: func(t *testing.T, params map[string]any) {
				if _, ok := params["sandbox"]; ok {
					t.Fatal("managed thread/start sent legacy sandbox")
				}
				if params["permissions"] != policy.ProfileID() {
					t.Fatal("managed profile missing")
				}
			}}})
			defer wait()
			called := false
			_, _, err := c.startOrResumeThread(context.Background(), ExecOptions{Cwd: policy.WorkspaceRoot(), CodexRuntimePolicy: testCodexPermissionRuntimePolicy(t, policy), OnCodexRuntimePolicyVerified: func() error { called = true; return nil }}, slog.Default())
			if tc.mismatch {
				if err == nil || called {
					t.Fatalf("mismatch err=%v callback=%v", err, called)
				}
			} else if err != nil || !called {
				t.Fatalf("valid err=%v callback=%v", err, called)
			}
		})
	}
}

func TestCodexManagedResumeOnlyFallsBackForMissingThread(t *testing.T) {
	policy := newTestCodexPermissionPolicy(t)
	for _, tc := range []struct {
		name, message string
		code          int
		wantCalls     int
	}{
		{"missing", "no rollout found for thread id old", -32600, 2},
		{"schema", "invalid approvalPolicy: no rollout found for thread id old", -32600, 1},
		{"wrong code", "no rollout found for thread id old", -32602, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, fs, _ := newTestCodexClient(t)
			script := []rpcResponse{{method: "thread/resume", errMsg: tc.message, errCode: tc.code}}
			if tc.wantCalls == 2 {
				script = append(script, rpcResponse{method: "thread/start", result: managedThreadResponse(t, policy, nil)})
			}
			wait := drainRPCScript(t, c, fs, script)
			defer wait()
			_, _, err := c.startOrResumeThread(context.Background(), ExecOptions{Cwd: policy.WorkspaceRoot(), ResumeSessionID: "old", CodexRuntimePolicy: testCodexPermissionRuntimePolicy(t, policy)}, slog.Default())
			if tc.wantCalls == 1 && err == nil {
				t.Fatal("security/schema resume error fell back fresh")
			}
			if tc.wantCalls == 2 && err != nil {
				t.Fatalf("explicit missing thread did not fall back: %v", err)
			}
		})
	}
}

func TestCodexManagedTurnPolicyHasNoLegacyOwner(t *testing.T) {
	policy := newTestCodexPermissionPolicy(t)
	params := map[string]any{"threadId": "thr", "input": []any{}}
	if err := applyCodexManagedTurnPolicy(params, policy); err != nil {
		t.Fatal(err)
	}
	if _, ok := params["sandboxPolicy"]; ok {
		t.Fatal("turn request contains sandboxPolicy")
	}
	params["permissions"] = "other"
	if err := validateCodexManagedTurnPolicy(params, policy); err == nil {
		t.Fatal("mutated turn policy accepted")
	}
}

func TestCodexManagedServerRequestsDecline(t *testing.T) {
	for _, tc := range []struct {
		method string
		want   string
	}{
		{"item/commandExecution/requestApproval", `"decision":"decline"`},
		{"item/fileChange/requestApproval", `"decision":"decline"`},
		{"item/permissions/requestApproval", `"permissions":{}`},
		{"mcpServer/elicitation/request", `"action":"decline"`},
	} {
		t.Run(tc.method, func(t *testing.T) {
			c, fs, _ := newTestCodexClient(t)
			c.runtimePolicy = CodexRuntimePolicy{kind: codexRuntimePolicyPermissionProfile, permissionPolicy: &CodexPermissionPolicy{}}
			c.handleLine(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":{"permissions":{"network":{"enabled":true}}}}`, tc.method))
			lines := fs.Lines()
			if len(lines) != 1 || !strings.Contains(lines[0], tc.want) {
				t.Fatalf("response=%q want %s", lines, tc.want)
			}
			if strings.Contains(lines[0], `"enabled":true`) {
				t.Fatal("permission request was echoed")
			}
		})
	}
}

func TestCodexManagedReviewNotificationsCompactAndFailClosed(t *testing.T) {
	var messages []Message
	c := &codexClient{cfg: Config{Logger: slog.Default()}, runtimePolicy: CodexRuntimePolicy{kind: codexRuntimePolicyPermissionProfile, permissionPolicy: &CodexPermissionPolicy{}}, onMessage: func(m Message) { messages = append(messages, m) }}
	c.handleManagedReviewNotification("item/autoApprovalReview/started", map[string]any{"reviewId": "r1", "review": map[string]any{"status": "inProgress"}})
	for _, status := range []string{"approved", "denied", "timedOut", "aborted"} {
		c.handleManagedReviewNotification("item/autoApprovalReview/completed", map[string]any{"reviewId": "r1-" + status, "review": map[string]any{"status": status, "rationale": "token=supersecret " + strings.Repeat("x", 800)}})
	}
	c.handleManagedReviewNotification("guardianWarning", map[string]any{"message": "Authorization: Bearer secret-value"})
	wantStatuses := []string{"started", "approved", "denied", "timeout", "aborted", "warning"}
	if len(messages) != len(wantStatuses) {
		t.Fatalf("messages=%+v", messages)
	}
	for i, message := range messages {
		if message.Status != wantStatuses[i] {
			t.Fatalf("message[%d].status=%q want %q; messages=%+v", i, message.Status, wantStatuses[i], messages)
		}
		if len(message.Content) > 540 || strings.Contains(message.Content, "supersecret") || strings.Contains(message.Content, "secret-value") {
			t.Fatalf("unsanitized review message: %q", message.Content)
		}
	}
	c.handleManagedReviewNotification("item/autoApprovalReview/completed", map[string]any{"reviewId": "r2", "review": map[string]any{"status": "futureStatus"}})
	if c.getTurnError() == "" || messages[len(messages)-1].Status != "invalid" {
		t.Fatal("unknown review status did not fail closed")
	}
}
