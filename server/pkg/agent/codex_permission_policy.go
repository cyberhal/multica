package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	codexManagedProfilePrefix = "multica-task-"
	codexManagedReviewer      = "auto_review"
	codexManagedProfileParent = ":workspace"
	codexExternalApproval     = "never"
	codexExternalSandboxMode  = "danger-full-access"
	codexExternalSandboxType  = "dangerFullAccess"
)

var codexManagedProfileIDRe = regexp.MustCompile(`^multica-task-[A-Za-z0-9_-]+$`)

// CodexPermissionPolicy is an immutable selection of the daemon-owned Codex
// permission profile and the filesystem roots whose effective projection the
// app-server must prove. Its fields are deliberately private so lower-priority
// callers cannot mutate the policy after construction.
type CodexPermissionPolicy struct {
	profileID     string
	workspaceRoot string
	writableRoots []string
}

// NewCodexPermissionPolicy creates the opt-in Codex policy. writableRoots must
// contain exactly the already-created task HOME and exact task temp directory.
func NewCodexPermissionPolicy(profileID, workspaceRoot string, writableRoots []string) (*CodexPermissionPolicy, error) {
	if !codexManagedProfileIDRe.MatchString(profileID) {
		return nil, fmt.Errorf("codex permission profile id must use the %q daemon namespace", codexManagedProfilePrefix)
	}
	workspace, err := canonicalCodexPolicyPath(workspaceRoot)
	if err != nil {
		return nil, fmt.Errorf("codex permission workspace: %w", err)
	}
	if len(writableRoots) != 2 {
		return nil, fmt.Errorf("codex permission policy requires exactly task HOME and task temp writable roots")
	}
	roots := make([]string, len(writableRoots))
	seen := map[string]bool{workspace: true}
	for i, root := range writableRoots {
		canonical, err := canonicalCodexPolicyPath(root)
		if err != nil {
			return nil, fmt.Errorf("codex permission writable root %d: %w", i, err)
		}
		if seen[canonical] {
			return nil, fmt.Errorf("codex permission roots must be distinct")
		}
		seen[canonical] = true
		roots[i] = canonical
	}
	return &CodexPermissionPolicy{profileID: profileID, workspaceRoot: workspace, writableRoots: roots}, nil
}

func canonicalCodexPolicyPath(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("path must be absolute")
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", path, err)
	}
	return filepath.Clean(resolved), nil
}

// ProfileID returns the daemon-owned profile identifier.
func (p *CodexPermissionPolicy) ProfileID() string {
	if p == nil {
		return ""
	}
	return p.profileID
}

// WorkspaceRoot returns the canonical task workspace.
func (p *CodexPermissionPolicy) WorkspaceRoot() string {
	if p == nil {
		return ""
	}
	return p.workspaceRoot
}

// WritableRoots returns a copy containing task HOME and exact task temp.
func (p *CodexPermissionPolicy) WritableRoots() []string {
	if p == nil {
		return nil
	}
	return append([]string(nil), p.writableRoots...)
}

func (p *CodexPermissionPolicy) snapshot(cwd string) (*CodexPermissionPolicy, error) {
	if p == nil {
		return nil, nil
	}
	copyPolicy, err := NewCodexPermissionPolicy(p.profileID, p.workspaceRoot, p.writableRoots)
	if err != nil {
		return nil, err
	}
	canonicalCWD, err := canonicalCodexPolicyPath(cwd)
	if err != nil {
		return nil, fmt.Errorf("codex execution cwd: %w", err)
	}
	if canonicalCWD != copyPolicy.workspaceRoot {
		return nil, fmt.Errorf("codex execution cwd does not match managed permission workspace")
	}
	return copyPolicy, nil
}

func codexManagedApprovalPolicy() map[string]any {
	return map[string]any{"granular": map[string]any{
		"sandbox_approval": false, "rules": true, "mcp_elicitations": true,
		"request_permissions": false, "skill_approval": true,
	}}
}

func applyCodexManagedThreadPolicy(params map[string]any, policy *CodexPermissionPolicy) {
	if policy == nil {
		return
	}
	delete(params, "sandbox")
	params["permissions"] = policy.profileID
	params["approvalPolicy"] = codexManagedApprovalPolicy()
	params["approvalsReviewer"] = codexManagedReviewer
	params["runtimeWorkspaceRoots"] = []string{policy.workspaceRoot}
}

func applyCodexRuntimeThreadPolicy(params map[string]any, policy CodexRuntimePolicy) {
	switch {
	case policy.isPermissionProfile():
		applyCodexManagedThreadPolicy(params, policy.permissionPolicy)
	case policy.isExternalSRT():
		delete(params, "permissions")
		delete(params, "approvalsReviewer")
		delete(params, "runtimeWorkspaceRoots")
		params["approvalPolicy"] = codexExternalApproval
		params["sandbox"] = codexExternalSandboxMode
	}
}

func applyCodexManagedTurnPolicy(params map[string]any, policy *CodexPermissionPolicy) error {
	if policy == nil {
		return nil
	}
	if _, exists := params["sandboxPolicy"]; exists {
		return fmt.Errorf("codex managed permission turn must not contain sandboxPolicy")
	}
	params["permissions"] = policy.profileID
	params["approvalPolicy"] = codexManagedApprovalPolicy()
	params["approvalsReviewer"] = codexManagedReviewer
	params["runtimeWorkspaceRoots"] = []string{policy.workspaceRoot}
	return validateCodexManagedTurnPolicy(params, policy)
}

func validateCodexManagedTurnPolicy(params map[string]any, policy *CodexPermissionPolicy) error {
	if _, exists := params["sandboxPolicy"]; exists {
		return fmt.Errorf("codex managed permission turn contains legacy sandboxPolicy")
	}
	if params["permissions"] != policy.profileID || params["approvalsReviewer"] != codexManagedReviewer {
		return fmt.Errorf("codex managed permission turn policy selection mismatch")
	}
	if !reflect.DeepEqual(params["approvalPolicy"], codexManagedApprovalPolicy()) {
		return fmt.Errorf("codex managed permission turn granular approval policy mismatch")
	}
	if !reflect.DeepEqual(params["runtimeWorkspaceRoots"], []string{policy.workspaceRoot}) {
		return fmt.Errorf("codex managed permission turn workspace roots mismatch")
	}
	return nil
}

func applyCodexRuntimeTurnPolicy(params map[string]any, policy CodexRuntimePolicy) error {
	switch {
	case policy.isPermissionProfile():
		return applyCodexManagedTurnPolicy(params, policy.permissionPolicy)
	case policy.isExternalSRT():
		delete(params, "permissions")
		delete(params, "approvalsReviewer")
		delete(params, "runtimeWorkspaceRoots")
		params["approvalPolicy"] = codexExternalApproval
		params["sandboxPolicy"] = map[string]any{"type": codexExternalSandboxType}
		return validateCodexRuntimeTurnPolicy(params, policy)
	default:
		return nil
	}
}

func validateCodexRuntimeTurnPolicy(params map[string]any, policy CodexRuntimePolicy) error {
	if policy.isPermissionProfile() {
		return validateCodexManagedTurnPolicy(params, policy.permissionPolicy)
	}
	if !policy.isExternalSRT() {
		return nil
	}
	if params["approvalPolicy"] != codexExternalApproval {
		return errors.New("Codex external-SRT turn approval policy mismatch")
	}
	if !reflect.DeepEqual(params["sandboxPolicy"], map[string]any{"type": codexExternalSandboxType}) {
		return errors.New("Codex external-SRT turn sandbox policy mismatch")
	}
	for _, key := range []string{"permissions", "approvalsReviewer", "runtimeWorkspaceRoots"} {
		if _, exists := params[key]; exists {
			return fmt.Errorf("Codex external-SRT turn contains named-profile field %s", key)
		}
	}
	return nil
}

func validateCodexRuntimeThreadResponse(result json.RawMessage, policy CodexRuntimePolicy) (string, error) {
	if policy.isPermissionProfile() {
		return validateCodexManagedThreadResponse(result, policy.permissionPolicy)
	}
	if !policy.isExternalSRT() {
		return extractThreadID(result), nil
	}
	return validateCodexExternalThreadResponse(result)
}

func validateCodexExternalThreadResponse(result json.RawMessage) (string, error) {
	var response struct {
		ActivePermissionProfile json.RawMessage `json:"activePermissionProfile"`
		ApprovalPolicy          json.RawMessage `json:"approvalPolicy"`
		ApprovalsReviewer       string          `json:"approvalsReviewer"`
		Permissions             json.RawMessage `json:"permissions"`
		RuntimeWorkspaceRoots   []string        `json:"runtimeWorkspaceRoots"`
		Sandbox                 json.RawMessage `json:"sandbox"`
		Thread                  struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(result, &response); err != nil {
		return "", fmt.Errorf("decode external-SRT Codex thread response: %w", err)
	}
	if response.Thread.ID == "" {
		return "", errors.New("external-SRT Codex thread response has no thread id")
	}
	var approval string
	if len(response.ApprovalPolicy) == 0 || json.Unmarshal(response.ApprovalPolicy, &approval) != nil || approval != codexExternalApproval {
		return "", errors.New("external-SRT Codex thread response approval policy mismatch")
	}
	var sandbox struct {
		Type string `json:"type"`
	}
	if len(response.Sandbox) == 0 || decodeCodexStrictJSON(response.Sandbox, &sandbox) != nil || sandbox.Type != codexExternalSandboxType {
		return "", errors.New("external-SRT Codex thread response dangerFullAccess projection mismatch")
	}
	if response.ApprovalsReviewer != "user" {
		return "", errors.New("external-SRT Codex thread response approvals reviewer mismatch")
	}
	if !rawCodexJSONAbsentOrNull(response.ActivePermissionProfile) || !rawCodexJSONAbsentOrNull(response.Permissions) || len(response.RuntimeWorkspaceRoots) != 0 {
		return "", errors.New("external-SRT Codex thread response contains a competing permission owner")
	}
	return response.Thread.ID, nil
}

func rawCodexJSONAbsentOrNull(value json.RawMessage) bool {
	return len(value) == 0 || strings.TrimSpace(string(value)) == "null"
}

func validateCodexManagedThreadResponse(result json.RawMessage, policy *CodexPermissionPolicy) (string, error) {
	var response struct {
		ActivePermissionProfile *struct {
			ID      string  `json:"id"`
			Extends *string `json:"extends"`
		} `json:"activePermissionProfile"`
		ApprovalPolicy        json.RawMessage `json:"approvalPolicy"`
		ApprovalsReviewer     string          `json:"approvalsReviewer"`
		RuntimeWorkspaceRoots []string        `json:"runtimeWorkspaceRoots"`
		Sandbox               json.RawMessage `json:"sandbox"`
		Thread                struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(result, &response); err != nil {
		return "", fmt.Errorf("decode managed Codex thread response: %w", err)
	}
	if response.Thread.ID == "" {
		return "", fmt.Errorf("managed Codex thread response has no thread id")
	}
	if response.ActivePermissionProfile == nil || response.ActivePermissionProfile.ID != policy.profileID ||
		response.ActivePermissionProfile.Extends == nil || *response.ActivePermissionProfile.Extends != codexManagedProfileParent {
		return "", fmt.Errorf("managed Codex thread response active permission profile mismatch")
	}
	if response.ApprovalsReviewer != codexManagedReviewer {
		return "", fmt.Errorf("managed Codex thread response reviewer mismatch")
	}
	var approval map[string]any
	if len(response.ApprovalPolicy) == 0 || json.Unmarshal(response.ApprovalPolicy, &approval) != nil || !reflect.DeepEqual(approval, codexManagedApprovalPolicy()) {
		return "", fmt.Errorf("managed Codex thread response granular approval policy mismatch")
	}
	actualWorkspace, err := canonicalCodexResponsePaths(response.RuntimeWorkspaceRoots)
	if err != nil || !reflect.DeepEqual(actualWorkspace, []string{policy.workspaceRoot}) {
		return "", fmt.Errorf("managed Codex thread response runtime workspace roots mismatch")
	}
	var sandbox struct {
		Type                string   `json:"type"`
		WritableRoots       []string `json:"writableRoots"`
		NetworkAccess       *bool    `json:"networkAccess"`
		ExcludeTmpdirEnvVar *bool    `json:"excludeTmpdirEnvVar"`
		ExcludeSlashTmp     *bool    `json:"excludeSlashTmp"`
	}
	if len(response.Sandbox) == 0 || decodeCodexStrictJSON(response.Sandbox, &sandbox) != nil || sandbox.Type != "workspaceWrite" ||
		sandbox.NetworkAccess == nil || !*sandbox.NetworkAccess || sandbox.ExcludeTmpdirEnvVar == nil || *sandbox.ExcludeTmpdirEnvVar ||
		sandbox.ExcludeSlashTmp == nil || !*sandbox.ExcludeSlashTmp {
		return "", fmt.Errorf("managed Codex thread response workspaceWrite projection mismatch")
	}
	actualWritable, err := canonicalCodexResponsePaths(sandbox.WritableRoots)
	// workspaceWrite grants the runtime workspace root implicitly; the
	// writableRoots projection contains only additional grants. The workspace
	// root is proved independently through runtimeWorkspaceRoots above.
	expectedWritable := policy.writableRoots
	if err != nil || !sameCodexPathSet(actualWritable, expectedWritable) {
		return "", fmt.Errorf("managed Codex thread response writable roots mismatch (got=%d want=%d canonicalization_error=%t)", len(actualWritable), len(expectedWritable), err != nil)
	}
	return response.Thread.ID, nil
}

func decodeCodexStrictJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multiple JSON values")
		}
		return err
	}
	return nil
}

func canonicalCodexResponsePaths(paths []string) ([]string, error) {
	out := make([]string, len(paths))
	for i, path := range paths {
		canonical, err := canonicalCodexPolicyPath(path)
		if err != nil {
			return nil, err
		}
		out[i] = canonical
	}
	return out, nil
}

func sameCodexPathSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	a = append([]string(nil), a...)
	b = append([]string(nil), b...)
	sort.Strings(a)
	sort.Strings(b)
	return reflect.DeepEqual(a, b)
}

func buildCodexManagedArgs(opts ExecOptions, logger *slog.Logger) ([]string, error) {
	// Normalize with the same path as legacy launch args before inspecting
	// shell-quoted and inline spellings.
	args := NormalizeCodexLaunchArgs(opts.ExtraArgs, opts.CustomArgs, opts.McpConfig, logger)
	if opts.ServiceTier == codexFastServiceTier {
		args = enforceCodexFastMode(args, logger)
	}
	if err := rejectCodexManagedSecurityArgs(args); err != nil {
		return nil, err
	}
	return append([]string{"app-server", "--listen", "stdio://", "--strict-config"}, args...), nil
}

func rejectCodexManagedSecurityArgs(args []string) error {
	for i := 0; i < len(args); i++ {
		arg := unshellQuoteArg(args[i])
		flag, inline, hasInline := splitCodexFlag(arg)
		switch flag {
		case "-p", "--profile", "--config-profile", "-s", "--sandbox", "--dangerously-bypass-approvals-and-sandbox",
			"--dangerously-bypass-hook-trust", "--dangerously-skip-permissions", "--full-auto", "--yolo", "--add-dir", "-a", "--ask-for-approval", "--permission-profile",
			"--permissions", "-C", "--cd":
			return fmt.Errorf("codex managed runtime policy rejects security argument %q", flag)
		case "--enable", "--disable":
			value, consumed, err := codexArgValue(args, i, inline, hasInline)
			if err != nil {
				return err
			}
			if consumed {
				i++
			}
			feature := strings.ReplaceAll(strings.TrimSpace(value), "-", "_")
			if feature == "network_proxy" {
				return fmt.Errorf("codex managed runtime policy rejects network proxy feature override")
			}
		case "-c", "--config":
			value, consumed, err := codexArgValue(args, i, inline, hasInline)
			if err != nil {
				return err
			}
			if consumed {
				i++
			}
			security, err := isCodexManagedSecurityConfig(value)
			if err != nil {
				return fmt.Errorf("codex managed runtime policy cannot prove config override safe: %w", err)
			}
			if security {
				return fmt.Errorf("codex managed runtime policy rejects security config override")
			}
		default:
			if strings.HasPrefix(flag, "-p") || strings.HasPrefix(flag, "-s") || strings.HasPrefix(flag, "-a") || strings.HasPrefix(flag, "-C") || strings.HasPrefix(flag, "-c") {
				return fmt.Errorf("codex managed runtime policy rejects compact security/config argument %q", flag)
			}
		}
	}
	return nil
}

func splitCodexFlag(arg string) (string, string, bool) {
	if idx := strings.IndexByte(arg, '='); idx > 0 {
		return arg[:idx], arg[idx+1:], true
	}
	if len(arg) > 2 && strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") {
		switch arg[:2] {
		case "-p", "-s", "-a", "-C", "-c":
			return arg[:2], arg[2:], true
		}
	}
	return arg, "", false
}

func codexArgValue(args []string, i int, inline string, hasInline bool) (string, bool, error) {
	if hasInline {
		return unshellQuoteArg(inline), false, nil
	}
	if i+1 >= len(args) {
		return "", false, fmt.Errorf("codex managed runtime policy rejects flag with missing value")
	}
	return unshellQuoteArg(args[i+1]), true, nil
}

func isCodexManagedSecurityConfig(value string) (bool, error) {
	key := value
	if idx := strings.IndexByte(value, '='); idx >= 0 {
		key = value[:idx]
	}
	parts := strings.Split(key, ".")
	if len(parts) == 0 {
		return false, fmt.Errorf("empty config key")
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
		if unquoted, ok := stripSurroundingQuotes(parts[i]); ok {
			parts[i] = unquoted
		}
		if parts[i] == "" || strings.ContainsAny(parts[i], "'\"") {
			return false, fmt.Errorf("unparseable config key")
		}
	}
	root := parts[0]
	switch root {
	case "default_permissions", "profile", "config_profile", "permission_profile", "approval_policy", "approvals_reviewer", "permissions", "sandbox_mode",
		"sandbox_workspace_write", "sandbox_permissions", "sandbox", "auto_review", "network_proxy", "windows", "profiles", "projects":
		return true, nil
	case "features":
		return len(parts) == 1 || (len(parts) > 1 && strings.ReplaceAll(parts[1], "-", "_") == "network_proxy"), nil
	}
	return false, nil
}

func compactCodexReviewText(value string) string {
	value = strings.Join(strings.Fields(sanitizeCodexDiagnostic(value)), " ")
	const maxBytes = 400
	if len(value) <= maxBytes {
		return value
	}
	value = value[:maxBytes]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return strings.TrimSpace(value) + "…"
}

func (c *codexClient) handleManagedReviewNotification(method string, params map[string]any) {
	fail := func(reason string) {
		msg := "invalid Codex Auto-review event: " + reason
		c.setTurnError(msg)
		if c.onMessage != nil {
			c.onMessage(Message{Type: MessageReview, Status: "invalid", Content: msg})
		}
	}
	if method == "guardianWarning" {
		message, _ := params["message"].(string)
		message = compactCodexReviewText(message)
		if message == "" {
			fail("guardian warning has no message")
			return
		}
		if c.onMessage != nil {
			c.onMessage(Message{Type: MessageReview, Status: "warning", Content: message})
		}
		return
	}
	reviewID, _ := params["reviewId"].(string)
	review, _ := params["review"].(map[string]any)
	status, _ := review["status"].(string)
	if reviewID == "" || review == nil {
		fail("missing review identity or payload")
		return
	}
	if method == "item/autoApprovalReview/started" {
		if status != "inProgress" {
			fail("unexpected started status")
			return
		}
		if c.onMessage != nil {
			c.onMessage(Message{Type: MessageReview, CallID: reviewID, Status: "started", Content: "Codex Auto-review started"})
		}
		return
	}
	statusMap := map[string]string{"approved": "approved", "denied": "denied", "timedOut": "timeout", "aborted": "aborted"}
	compactStatus, ok := statusMap[status]
	if !ok {
		fail("unknown completed status")
		return
	}
	rationale, _ := review["rationale"].(string)
	content := "Codex Auto-review " + compactStatus
	if rationale = compactCodexReviewText(rationale); rationale != "" {
		content += ": " + rationale
	}
	if c.onMessage != nil {
		c.onMessage(Message{Type: MessageReview, CallID: reviewID, Status: compactStatus, Content: content})
	}
}
