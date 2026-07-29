package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

const codexPermissionCapabilityCommandTimeout = 20 * time.Second

// CodexPermissionCapability identifies the exact executable whose schema and
// real sandbox entry point were proved before an opted-in task can start.
// Version is diagnostic only; it never makes an unsupported executable pass.
type CodexPermissionCapability struct {
	ExecutablePath string
	SHA256         string
	Version        string
}

type codexCapabilityCommandRunner func(context.Context, string, string, map[string]string, ...string) ([]byte, error)

// ProbeCodexPermissionProfileCapability validates the actual configured Codex
// executable, not a version threshold. It checks the experimental protocol
// schema and starts the named profile through the real macOS sandbox command.
// The later thread start/resume response remains the authoritative effective-
// policy proof for the task itself.
func ProbeCodexPermissionProfileCapability(
	ctx context.Context,
	cfg Config,
	cwd, taskTempDir, profileID string,
) (CodexPermissionCapability, error) {
	return probeCodexPermissionProfileCapability(ctx, cfg, cwd, taskTempDir, profileID, runtime.GOOS, runCodexCapabilityCommand)
}

func probeCodexPermissionProfileCapability(
	ctx context.Context,
	cfg Config,
	cwd, taskTempDir, profileID string,
	goos string,
	run codexCapabilityCommandRunner,
) (CodexPermissionCapability, error) {
	var capability CodexPermissionCapability
	if goos != "darwin" {
		return capability, fmt.Errorf("Codex named permission profile capability requires macOS (host=%s)", goos)
	}
	if run == nil {
		return capability, errors.New("Codex named permission profile capability runner is missing")
	}
	if !codexManagedProfileIDRe.MatchString(profileID) {
		return capability, errors.New("Codex named permission profile capability received an invalid daemon profile id")
	}
	canonicalCWD, err := canonicalCodexPolicyPath(cwd)
	if err != nil {
		return capability, fmt.Errorf("Codex named permission profile capability workspace: %w", err)
	}
	canonicalTemp, err := canonicalCodexPolicyPath(taskTempDir)
	if err != nil {
		return capability, fmt.Errorf("Codex named permission profile capability temp: %w", err)
	}

	execPath := strings.TrimSpace(cfg.ExecutablePath)
	if execPath == "" {
		execPath = "codex"
	}
	resolved, err := exec.LookPath(execPath)
	if err != nil {
		return capability, fmt.Errorf("Codex named permission profile executable %q was not found: %w", execPath, err)
	}
	if resolved, err = filepath.Abs(resolved); err != nil {
		return capability, fmt.Errorf("resolve Codex executable %q: %w", execPath, err)
	}
	if evaluated, evalErr := filepath.EvalSymlinks(resolved); evalErr == nil {
		resolved = evaluated
	} else {
		return capability, fmt.Errorf("resolve Codex executable identity %q: %w", resolved, evalErr)
	}
	digest, err := sha256File(resolved)
	if err != nil {
		return capability, fmt.Errorf("hash Codex executable identity %q: %w", resolved, err)
	}
	capability.ExecutablePath = resolved
	capability.SHA256 = digest

	versionOut, err := runCodexCapabilityStep(ctx, run, resolved, canonicalCWD, cfg.Env, "--version")
	if err != nil {
		return capability, fmt.Errorf("probe Codex executable %q version: %w", resolved, err)
	}
	capability.Version = compactCodexCapabilityOutput(string(versionOut))

	schemaDir, err := os.MkdirTemp(canonicalTemp, ".codex-permission-capability-")
	if err != nil {
		return capability, fmt.Errorf("create Codex capability schema directory: %w", err)
	}
	defer os.RemoveAll(schemaDir)
	if _, err := runCodexCapabilityStep(ctx, run, resolved, canonicalCWD, cfg.Env,
		"app-server", "generate-json-schema", "--experimental", "--out", schemaDir); err != nil {
		return capability, fmt.Errorf("probe Codex executable %q protocol schema: %w", resolved, err)
	}
	if err := validateCodexPermissionCapabilitySchema(schemaDir); err != nil {
		return capability, fmt.Errorf("Codex executable %q lacks required named-permission protocol capability: %w", resolved, err)
	}

	// This no-op command forces Codex to resolve the final task config, select
	// the named profile, and enter the real Seatbelt path. It spends no model
	// quota and cannot fall back to danger-full-access on failure.
	if _, err := runCodexCapabilityStep(ctx, run, resolved, canonicalCWD, cfg.Env,
		"sandbox", "-C", canonicalCWD, "-P", profileID, "--", "/usr/bin/true"); err != nil {
		return capability, fmt.Errorf("probe Codex executable %q named-profile sandbox: %w", resolved, err)
	}
	return capability, nil
}

func runCodexCapabilityStep(
	ctx context.Context,
	run codexCapabilityCommandRunner,
	executable, cwd string,
	env map[string]string,
	args ...string,
) ([]byte, error) {
	stepCtx, cancel := context.WithTimeout(ctx, codexPermissionCapabilityCommandTimeout)
	defer cancel()
	out, err := run(stepCtx, executable, cwd, env, args...)
	if err != nil {
		diagnostic := compactCodexCapabilityOutput(string(out))
		if diagnostic != "" {
			return nil, fmt.Errorf("%w: %s", err, diagnostic)
		}
		return nil, err
	}
	return out, nil
}

func runCodexCapabilityCommand(
	ctx context.Context,
	executable, cwd string,
	env map[string]string,
	args ...string,
) ([]byte, error) {
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = cwd
	cmd.Env = buildEnv(env)
	return cmd.CombinedOutput()
}

func sha256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verifyCodexExecutableIdentity(configuredPath, expectedRealPath, expectedSHA256 string) (string, error) {
	if strings.TrimSpace(expectedRealPath) == "" || strings.TrimSpace(expectedSHA256) == "" {
		return "", errors.New("managed Codex executable identity is incomplete")
	}
	resolved, err := exec.LookPath(configuredPath)
	if err != nil {
		return "", fmt.Errorf("resolve managed Codex executable %q: %w", configuredPath, err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("resolve managed Codex executable absolute path: %w", err)
	}
	resolved, err = filepath.EvalSymlinks(resolved)
	if err != nil {
		return "", fmt.Errorf("resolve managed Codex executable identity: %w", err)
	}
	expected, err := filepath.EvalSymlinks(filepath.Clean(expectedRealPath))
	if err != nil {
		return "", fmt.Errorf("resolve probed Codex executable identity: %w", err)
	}
	if resolved != expected {
		return "", fmt.Errorf("managed Codex executable identity changed after capability probe")
	}
	digest, err := sha256File(resolved)
	if err != nil {
		return "", fmt.Errorf("rehash managed Codex executable identity: %w", err)
	}
	if !strings.EqualFold(digest, expectedSHA256) {
		return "", fmt.Errorf("managed Codex executable digest changed after capability probe")
	}
	return resolved, nil
}

func compactCodexCapabilityOutput(value string) string {
	value = strings.Join(strings.Fields(sanitizeCodexDiagnostic(value)), " ")
	const maxBytes = 512
	if len(value) > maxBytes {
		value = value[:maxBytes]
		for !utf8.ValidString(value) {
			value = value[:len(value)-1]
		}
		value = strings.TrimSpace(value) + "…"
	}
	return value
}

type codexCapabilityJSONSchema struct {
	Type        json.RawMessage            `json:"type"`
	Required    []string                   `json:"required"`
	Properties  map[string]json.RawMessage `json:"properties"`
	Definitions map[string]json.RawMessage `json:"definitions"`
	OneOf       []json.RawMessage          `json:"oneOf"`
	AnyOf       []json.RawMessage          `json:"anyOf"`
	AllOf       []json.RawMessage          `json:"allOf"`
	Ref         string                     `json:"$ref"`
	Enum        []string                   `json:"enum"`
}

var codexThreadCapabilitySchemas = []struct {
	path     string
	response bool
}{
	{path: "v2/ThreadStartParams.json"},
	{path: "v2/ThreadResumeParams.json"},
	{path: "v2/TurnStartParams.json"},
	{path: "v2/ThreadStartResponse.json", response: true},
	{path: "v2/ThreadResumeResponse.json", response: true},
}

var codexMethodCapabilitySchemas = map[string][]string{
	"ClientRequest.json": {
		"permissionProfile/list",
	},
	"ServerNotification.json": {
		"item/autoApprovalReview/started",
		"item/autoApprovalReview/completed",
		"guardianWarning",
	},
}

const maxCodexCapabilitySchemaBytes = 8 << 20

func validateCodexPermissionCapabilitySchema(root string) error {
	for _, spec := range codexThreadCapabilitySchemas {
		doc, err := readCodexCapabilitySchema(root, spec.path)
		if err != nil {
			return err
		}
		if err := validateCodexThreadCapabilitySchema(spec.path, doc, spec.response); err != nil {
			return err
		}
	}
	for relative, methods := range codexMethodCapabilitySchemas {
		doc, err := readCodexCapabilitySchema(root, relative)
		if err != nil {
			return err
		}
		for _, method := range methods {
			if !codexSchemaHasMethodVariant(doc, method) {
				return fmt.Errorf("%s has no reachable %q method variant", relative, method)
			}
		}
	}
	for _, spec := range []struct {
		path, property, definition, enum string
	}{
		{"CommandExecutionRequestApprovalResponse.json", "decision", "CommandExecutionApprovalDecision", "decline"},
		{"FileChangeRequestApprovalResponse.json", "decision", "FileChangeApprovalDecision", "decline"},
		{"McpServerElicitationRequestResponse.json", "action", "McpServerElicitationAction", "decline"},
	} {
		doc, err := readCodexCapabilitySchema(root, spec.path)
		if err != nil {
			return err
		}
		if !codexSchemaIsObject(doc) || !codexContainsString(doc.Required, spec.property) ||
			!codexSchemaReferencesDefinition(doc.Properties[spec.property], spec.definition) ||
			!codexSchemaContainsEnum(doc.Definitions[spec.definition], spec.enum) {
			return fmt.Errorf("%s cannot prove the daemon's %q response", spec.path, spec.enum)
		}
	}
	permissions, err := readCodexCapabilitySchema(root, "PermissionsRequestApprovalResponse.json")
	if err != nil {
		return err
	}
	if !codexSchemaIsObject(permissions) || !codexContainsString(permissions.Required, "permissions") ||
		len(permissions.Properties["permissions"]) == 0 || len(permissions.Properties["scope"]) == 0 {
		return errors.New("PermissionsRequestApprovalResponse.json cannot prove empty turn-scoped permission responses")
	}
	return nil
}

func readCodexCapabilitySchema(root, relative string) (codexCapabilityJSONSchema, error) {
	var doc codexCapabilityJSONSchema
	path := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Stat(path)
	if err != nil {
		return doc, fmt.Errorf("read %s: %w", relative, err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxCodexCapabilitySchemaBytes {
		return doc, fmt.Errorf("%s must be a bounded regular JSON schema", relative)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return doc, fmt.Errorf("read %s: %w", relative, err)
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, fmt.Errorf("%s is not valid JSON: %w", relative, err)
	}
	return doc, nil
}

func validateCodexThreadCapabilitySchema(path string, doc codexCapabilityJSONSchema, response bool) error {
	if !codexSchemaIsObject(doc) {
		return fmt.Errorf("%s is not an object schema", path)
	}
	fields := []string{"permissions", "approvalPolicy", "approvalsReviewer", "runtimeWorkspaceRoots"}
	if response {
		fields = []string{"activePermissionProfile", "approvalPolicy", "approvalsReviewer", "runtimeWorkspaceRoots", "sandbox"}
		for _, required := range []string{"approvalPolicy", "approvalsReviewer", "sandbox", "thread"} {
			if !codexContainsString(doc.Required, required) {
				return fmt.Errorf("%s does not require %q", path, required)
			}
		}
	}
	for _, field := range fields {
		if len(doc.Properties[field]) == 0 {
			return fmt.Errorf("%s has no root property %q", path, field)
		}
	}
	if response {
		if !codexSchemaReferencesDefinition(doc.Properties["activePermissionProfile"], "ActivePermissionProfile") ||
			!codexSchemaReferencesDefinition(doc.Properties["sandbox"], "SandboxPolicy") {
			return fmt.Errorf("%s cannot prove active permission profile and sandbox response shapes", path)
		}
	} else if !codexSchemaPropertyHasType(doc.Properties["permissions"], "string") || !codexSchemaPropertyHasType(doc.Properties["runtimeWorkspaceRoots"], "array") {
		return fmt.Errorf("%s permission selection properties have the wrong shape", path)
	}
	if !codexSchemaReferencesDefinition(doc.Properties["approvalPolicy"], "AskForApproval") ||
		!codexSchemaReferencesDefinition(doc.Properties["approvalsReviewer"], "ApprovalsReviewer") ||
		!codexSchemaContainsEnum(doc.Definitions["ApprovalsReviewer"], "auto_review") ||
		!codexSchemaHasGranularApproval(doc.Definitions["AskForApproval"]) {
		return fmt.Errorf("%s cannot prove granular auto_review support", path)
	}
	return nil
}

func codexSchemaIsObject(doc codexCapabilityJSONSchema) bool {
	return codexSchemaHasType(doc.Type, "object")
}

func codexSchemaHasType(raw json.RawMessage, expected string) bool {
	var single string
	if json.Unmarshal(raw, &single) == nil {
		return single == expected
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return codexContainsString(many, expected)
	}
	return false
}

func codexSchemaPropertyHasType(raw json.RawMessage, expected string) bool {
	var doc codexCapabilityJSONSchema
	return json.Unmarshal(raw, &doc) == nil && codexSchemaHasType(doc.Type, expected)
}

func codexSchemaReferencesDefinition(raw json.RawMessage, definition string) bool {
	if len(raw) == 0 {
		return false
	}
	var doc codexCapabilityJSONSchema
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	if doc.Ref == "#/definitions/"+definition {
		return true
	}
	for _, branch := range append(append(doc.OneOf, doc.AnyOf...), doc.AllOf...) {
		if codexSchemaReferencesDefinition(branch, definition) {
			return true
		}
	}
	return false
}

func codexSchemaContainsEnum(raw json.RawMessage, expected string) bool {
	if len(raw) == 0 {
		return false
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	return codexSchemaValueContainsEnum(value, expected)
}

func codexSchemaValueContainsEnum(value any, expected string) bool {
	switch typed := value.(type) {
	case map[string]any:
		if enum, ok := typed["enum"].([]any); ok {
			for _, item := range enum {
				if item == expected {
					return true
				}
			}
		}
		for key, nested := range typed {
			if key != "description" && codexSchemaValueContainsEnum(nested, expected) {
				return true
			}
		}
	case []any:
		for _, nested := range typed {
			if codexSchemaValueContainsEnum(nested, expected) {
				return true
			}
		}
	}
	return false
}

func codexSchemaHasGranularApproval(raw json.RawMessage) bool {
	var doc codexCapabilityJSONSchema
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	for _, branch := range doc.OneOf {
		var variant codexCapabilityJSONSchema
		if json.Unmarshal(branch, &variant) != nil || !codexContainsString(variant.Required, "granular") {
			continue
		}
		var granular codexCapabilityJSONSchema
		if json.Unmarshal(variant.Properties["granular"], &granular) != nil {
			continue
		}
		all := true
		for _, field := range []string{"sandbox_approval", "rules", "mcp_elicitations", "request_permissions", "skill_approval"} {
			if len(granular.Properties[field]) == 0 {
				all = false
			}
		}
		if all {
			return true
		}
	}
	return false
}

func codexSchemaHasMethodVariant(doc codexCapabilityJSONSchema, method string) bool {
	for _, branch := range doc.OneOf {
		var variant codexCapabilityJSONSchema
		if json.Unmarshal(branch, &variant) != nil || !codexContainsString(variant.Required, "method") || !codexContainsString(variant.Required, "params") {
			continue
		}
		var methodSchema, paramsSchema codexCapabilityJSONSchema
		if json.Unmarshal(variant.Properties["method"], &methodSchema) != nil ||
			json.Unmarshal(variant.Properties["params"], &paramsSchema) != nil {
			continue
		}
		if codexContainsString(methodSchema.Enum, method) && paramsSchema.Ref != "" {
			return true
		}
	}
	return false
}

func codexContainsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}
