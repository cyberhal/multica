package execenv

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const codexPermissionProfilePrefix = "multica-task-"
const maxCodexPermissionConfigBytes int64 = 4 << 20

// SharedCodexConfigPath returns the base user config source used by the final
// materializer. Profile files are intentionally not selected or copied.
func SharedCodexConfigPath() string {
	return filepath.Join(resolveSharedCodexHome(), "config.toml")
}

// CodexPermissionProfileConfigInput is the complete input to the final
// task-local Codex config transaction. The caller must compute IncludeOnly
// from the final child environment; no later config.toml mutation is safe.
type CodexPermissionProfileConfigInput struct {
	SharedConfigPath            string
	ConfigPath                  string
	WorkDir                     string
	TaskHome                    string
	TaskTempDir                 string
	CodexHome                   string
	ShellEnvironmentIncludeOnly []string
	McpConfig                   json.RawMessage
	DisabledRuntimeSkills       []RuntimeSkillRefForEnv
	WorkspaceSkills             []SkillContextForEnv
}

// CodexPermissionProfileConfigResult is the immutable policy identity and
// canonical root set that daemon protocol requests must use after publishing
// the config.
type CodexPermissionProfileConfigResult struct {
	ProfileID   string
	WorkDir     string
	TaskHome    string
	TaskTempDir string
}

// CodexSecurityConfigConflictError identifies an input layer that attempts to
// own the daemon-managed security namespace.
type CodexSecurityConfigConflictError struct {
	Layer     string
	Path      string
	Namespace string
}

func (e *CodexSecurityConfigConflictError) Error() string {
	return fmt.Sprintf("codex managed runtime: %s security conflict at %s (%s)", e.Layer, e.Path, e.Namespace)
}

// CodexPermissionProfileID returns a daemon-owned profile id derived only from
// canonical execution roots. It never incorporates prompts, issue content,
// URLs, MCP output, or other agent-controlled text.
func CodexPermissionProfileID(workDir, taskHome, taskTempDir string) (string, error) {
	work, err := canonicalExistingDirectory("workspace", workDir)
	if err != nil {
		return "", err
	}
	home, err := canonicalRealDirectory("task HOME", taskHome)
	if err != nil {
		return "", err
	}
	temp, err := canonicalCodexTaskTempDirectory(taskTempDir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, value := range []string{work, home, temp} {
		_, _ = io.WriteString(h, value)
		_, _ = h.Write([]byte{0})
	}
	return codexPermissionProfilePrefix + hex.EncodeToString(h.Sum(nil))[:24], nil
}

// PrepareCodexPermissionProfilePaths creates the two non-workspace writable
// roots before config materialization. An empty taskTempDir gets a stable,
// daemon-derived direct child of /tmp so fresh and reuse can select the same
// exact carve-out.
func PrepareCodexPermissionProfilePaths(envRoot, taskTempDir string, logger *slog.Logger) (string, string, error) {
	root, err := canonicalExistingDirectory("task environment root", envRoot)
	if err != nil {
		return "", "", err
	}
	taskHome := filepath.Join(root, "home")
	if info, statErr := os.Lstat(taskHome); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", "", fmt.Errorf("Codex permission-profile task HOME must be a real directory under the task environment root")
		}
	} else if !os.IsNotExist(statErr) {
		return "", "", fmt.Errorf("stat Codex permission-profile task HOME: %w", statErr)
	}
	if err := ensureCodexTaskHomeConfigDir(taskHome); err != nil {
		return "", "", err
	}
	if err := prepareTaskHome(taskHome, logger); err != nil {
		return "", "", fmt.Errorf("prepare Codex permission-profile task HOME: %w", err)
	}

	expectedTemp, err := codexTaskTempPathForEnvRoot(root)
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(taskTempDir) == "" {
		taskTempDir = expectedTemp
	}
	taskTempDir, err = validateCodexTaskTempPath(taskTempDir)
	if err != nil {
		return "", "", err
	}
	if taskTempDir != expectedTemp {
		return "", "", errors.New("Codex permission-profile task temp does not belong to this task environment")
	}
	if info, statErr := os.Lstat(taskTempDir); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", "", fmt.Errorf("Codex permission-profile task temp %s is not a real directory", taskTempDir)
		}
	} else if !os.IsNotExist(statErr) {
		return "", "", fmt.Errorf("stat Codex permission-profile task temp: %w", statErr)
	} else if err := os.Mkdir(taskTempDir, 0o700); err != nil {
		return "", "", fmt.Errorf("create Codex permission-profile task temp: %w", err)
	}
	if err := os.Chmod(taskTempDir, 0o700); err != nil {
		return "", "", fmt.Errorf("secure Codex permission-profile task temp: %w", err)
	}
	taskHome, err = canonicalRealDirectory("task HOME", taskHome)
	if err != nil {
		return "", "", err
	}
	taskTempDir, err = canonicalCodexTaskTempDirectory(taskTempDir)
	if err != nil {
		return "", "", err
	}
	return taskHome, taskTempDir, nil
}

func codexTaskTempPathForEnvRoot(envRoot string) (string, error) {
	path, err := taskTempPathForEnvRoot(envRoot)
	if err != nil {
		return "", err
	}
	return validateCodexTaskTempPath(path)
}

func ensureCodexTaskHomeConfigDir(taskHome string) error {
	configDir := filepath.Join(taskHome, ".config")
	info, err := os.Lstat(configDir)
	switch {
	case os.IsNotExist(err):
		return nil
	case err != nil:
		return fmt.Errorf("stat Codex permission-profile task HOME config: %w", err)
	case info.Mode()&os.ModeSymlink != 0 || !info.IsDir():
		// The path is inside the daemon-owned task HOME. Remove only the entry,
		// never its symlink target, before prepareTaskHome writes seed links.
		if err := os.RemoveAll(configDir); err != nil {
			return fmt.Errorf("replace unsafe Codex permission-profile task HOME config: %w", err)
		}
	}
	return nil
}

func validateCodexTaskTempPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("Codex permission-profile task temp must be absolute")
	}
	clean := filepath.Clean(path)
	if !strings.HasPrefix(filepath.Base(clean), "multica-task-") {
		return "", fmt.Errorf("Codex permission-profile task temp must be a direct /tmp/multica-task-* directory")
	}
	wantParent, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		return "", fmt.Errorf("resolve /tmp for Codex permission profile: %w", err)
	}
	actualParent, err := filepath.EvalSymlinks(filepath.Dir(clean))
	if err != nil {
		return "", fmt.Errorf("resolve Codex permission-profile task temp parent: %w", err)
	}
	if actualParent != wantParent {
		return "", fmt.Errorf("Codex permission-profile task temp must be a direct /tmp/multica-task-* directory")
	}
	return filepath.Join(actualParent, filepath.Base(clean)), nil
}

// CodexPermissionProfileTaskEnv returns the daemon-owned HOME and exact temp
// overrides. These values must be layered after user custom_env so they cannot
// be redirected outside the profile roots.
func CodexPermissionProfileTaskEnv(taskHome, taskTempDir string) (map[string]string, error) {
	home, err := canonicalRealDirectory("task HOME", taskHome)
	if err != nil {
		return nil, err
	}
	temp, err := canonicalCodexTaskTempDirectory(taskTempDir)
	if err != nil {
		return nil, err
	}
	env := TaskHomeEnv(home)
	env["TMPDIR"] = temp
	env["TMP"] = temp
	env["TEMP"] = temp
	return env, nil
}

// PreflightCodexProjectSecurity rejects project inputs that Codex would layer
// above the task-local config and that could therefore create a second owner.
// Unrelated project configuration remains available to Codex.
func PreflightCodexProjectSecurity(workDir string) error {
	work, err := canonicalExistingDirectory("workspace", workDir)
	if err != nil {
		return err
	}
	codexDir := filepath.Join(work, ".codex")
	rulesPath := filepath.Join(codexDir, "rules")
	if _, err := os.Lstat(rulesPath); err == nil {
		return &CodexSecurityConfigConflictError{Layer: "project rules", Path: rulesPath, Namespace: ".codex/rules"}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect Codex project rules %s: %w", rulesPath, err)
	}

	configPath := filepath.Join(codexDir, "config.toml")
	data, err := readBoundedCodexConfig(configPath, true)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read Codex project config %s: %w", configPath, err)
	}
	cfg, err := decodeCodexConfig(data)
	if err != nil {
		return fmt.Errorf("parse Codex project config %s: %w", configPath, err)
	}
	if namespace := firstCodexProjectManagedNamespace(cfg); namespace != "" {
		return &CodexSecurityConfigConflictError{Layer: "project config", Path: configPath, Namespace: namespace}
	}
	return nil
}

// MaterializeCodexPermissionProfileConfig sanitizes the shared config,
// applies every daemon-owned config concern, validates the round trip, and
// atomically publishes exactly one final config.toml. Any failure occurs before
// rename and leaves the prior task-local config untouched.
func MaterializeCodexPermissionProfileConfig(input CodexPermissionProfileConfigInput) (CodexPermissionProfileConfigResult, error) {
	var result CodexPermissionProfileConfigResult
	codexHome, err := canonicalRealDirectory("CODEX_HOME", input.CodexHome)
	if err != nil {
		return result, err
	}
	configParent, parentErr := canonicalRealDirectory("config parent", filepath.Dir(input.ConfigPath))
	if !filepath.IsAbs(input.ConfigPath) || parentErr != nil || configParent != codexHome || filepath.Base(filepath.Clean(input.ConfigPath)) != "config.toml" {
		return result, errors.New("Codex permission-profile config path must be exactly CODEX_HOME/config.toml")
	}
	if err := validateSharedCodexConfigSource(input.SharedConfigPath, input.ConfigPath, codexHome); err != nil {
		return result, err
	}
	work, err := canonicalExistingDirectory("workspace", input.WorkDir)
	if err != nil {
		return result, err
	}
	home, err := canonicalRealDirectory("task HOME", input.TaskHome)
	if err != nil {
		return result, err
	}
	if filepath.Clean(filepath.Dir(home)) != filepath.Clean(filepath.Dir(codexHome)) || filepath.Base(home) != "home" {
		return result, errors.New("Codex permission-profile task HOME must be the task environment's home directory")
	}
	expectedCodexHome := filepath.Join(filepath.Dir(home), codexHomeDirName)
	if codexHome != expectedCodexHome || work == codexHome || work == home {
		return result, errors.New("Codex permission-profile CODEX_HOME must be the task environment's fixed codex-home directory outside writable roots")
	}
	if isPathUnder(work, codexHome) {
		return result, errors.New("Codex permission-profile CODEX_HOME must be outside the writable workspace")
	}
	temp, err := canonicalCodexTaskTempDirectory(input.TaskTempDir)
	if err != nil {
		return result, err
	}
	expectedTemp, err := codexTaskTempPathForEnvRoot(filepath.Dir(codexHome))
	if err != nil {
		return result, err
	}
	if temp != expectedTemp {
		return result, errors.New("Codex permission-profile task temp does not belong to this task environment")
	}
	if work == temp || codexHome == temp || home == temp {
		return result, errors.New("Codex permission-profile workspace, task HOME, task temp, and CODEX_HOME must be distinct")
	}
	if err := PreflightCodexProjectSecurity(work); err != nil {
		return result, err
	}
	profileID, err := CodexPermissionProfileID(work, home, temp)
	if err != nil {
		return result, err
	}
	result = CodexPermissionProfileConfigResult{ProfileID: profileID, WorkDir: work, TaskHome: home, TaskTempDir: temp}

	data, err := readOptionalCodexConfig(input.SharedConfigPath)
	if err != nil {
		return CodexPermissionProfileConfigResult{}, fmt.Errorf("read shared Codex config: %w", err)
	}
	cfg, err := decodeCodexConfig(data)
	if err != nil {
		return CodexPermissionProfileConfigResult{}, fmt.Errorf("parse shared Codex config: %w", err)
	}
	sanitizeCodexSecurityNamespace(cfg)
	stripSharedCodexSkillRegistry(cfg)
	if err := applyCodexManagedRuntimeSettings(cfg, input); err != nil {
		return CodexPermissionProfileConfigResult{}, err
	}
	if err := applyCodexManagedMCP(cfg, input.McpConfig); err != nil {
		return CodexPermissionProfileConfigResult{}, err
	}
	applyCodexPermissionProfile(cfg, profileID, home, temp)

	encoded, err := toml.Marshal(cfg)
	if err != nil {
		return CodexPermissionProfileConfigResult{}, fmt.Errorf("render Codex permission-profile config: %w", err)
	}
	if err := validateCodexPermissionProfileConfig(encoded, result); err != nil {
		return CodexPermissionProfileConfigResult{}, err
	}
	if err := atomicReplaceCodexConfig(input.ConfigPath, encoded); err != nil {
		return CodexPermissionProfileConfigResult{}, err
	}
	return result, nil
}

func canonicalExistingDirectory(label, path string) (string, error) {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("Codex permission-profile %s must be an absolute existing directory", label)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("resolve Codex permission-profile %s: %w", label, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat Codex permission-profile %s: %w", label, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("Codex permission-profile %s is not a directory", label)
	}
	return resolved, nil
}

func canonicalRealDirectory(label, path string) (string, error) {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("Codex permission-profile %s must be an absolute existing directory", label)
	}
	clean := filepath.Clean(path)
	info, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("stat Codex permission-profile %s: %w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("Codex permission-profile %s must be a real directory", label)
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", fmt.Errorf("resolve Codex permission-profile %s: %w", label, err)
	}
	return resolved, nil
}

func canonicalCodexTaskTempDirectory(path string) (string, error) {
	validated, err := validateCodexTaskTempPath(path)
	if err != nil {
		return "", err
	}
	real, err := canonicalRealDirectory("task temp", validated)
	if err != nil {
		return "", err
	}
	if real != validated {
		return "", errors.New("Codex permission-profile task temp must not resolve outside its exact /tmp directory")
	}
	return real, nil
}

func readOptionalCodexConfig(path string) ([]byte, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("shared config path is required")
	}
	data, err := readBoundedCodexConfig(path, false)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return data, err
}

func readBoundedCodexConfig(path string, rejectSymlink bool) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if rejectSymlink && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("Codex security config must not be a symlink: %s", path)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(path)
		if err != nil {
			return nil, err
		}
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("Codex security config must be a regular file: %s", path)
	}
	if info.Size() > maxCodexPermissionConfigBytes {
		return nil, fmt.Errorf("Codex security config exceeds %d bytes: %s", maxCodexPermissionConfigBytes, path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || opened.Size() > maxCodexPermissionConfigBytes {
		return nil, fmt.Errorf("Codex security config changed while opening: %s", path)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxCodexPermissionConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxCodexPermissionConfigBytes {
		return nil, fmt.Errorf("Codex security config exceeds %d bytes: %s", maxCodexPermissionConfigBytes, path)
	}
	return data, nil
}

func validateSharedCodexConfigSource(sharedPath, destinationPath, codexHome string) error {
	if strings.TrimSpace(sharedPath) == "" || !filepath.IsAbs(sharedPath) {
		return errors.New("Codex permission-profile shared config path must be absolute")
	}
	if filepath.Clean(sharedPath) == filepath.Clean(destinationPath) {
		return errors.New("Codex permission-profile shared config must not be the task-local destination")
	}
	if parent, err := canonicalRealDirectory("shared config parent", filepath.Dir(sharedPath)); err == nil && parent == codexHome {
		return errors.New("Codex permission-profile shared config must be outside task CODEX_HOME")
	}
	sharedInfo, sharedErr := os.Stat(sharedPath)
	destinationInfo, destinationErr := os.Stat(destinationPath)
	if sharedErr == nil && destinationErr == nil && os.SameFile(sharedInfo, destinationInfo) {
		return errors.New("Codex permission-profile shared config aliases the task-local destination")
	}
	return nil
}

func decodeCodexConfig(data []byte) (map[string]any, error) {
	cfg := make(map[string]any)
	if len(strings.TrimSpace(string(data))) == 0 {
		return cfg, nil
	}
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

var codexSecurityRootKeys = []string{
	"approval_policy",
	"approvals_reviewer",
	"default_permissions",
	"permissions",
	"profile",
	"sandbox_mode",
	"sandbox_permissions",
	"sandbox_workspace_write",
}

func sanitizeCodexSecurityNamespace(cfg map[string]any) {
	stripCodexSecurityLayer(cfg)
	profiles, _ := cfg["profiles"].(map[string]any)
	for _, value := range profiles {
		if profile, ok := value.(map[string]any); ok {
			stripCodexSecurityLayer(profile)
			stripCodexManagedRuntimeLayer(profile)
		}
	}
}

func stripCodexSecurityLayer(layer map[string]any) {
	for _, key := range codexSecurityRootKeys {
		delete(layer, key)
	}
	deleteNestedMapKey(layer, "auto_review", "policy")
	deleteNestedMapKey(layer, "features", "network_proxy")
	deleteNestedMapKey(layer, "windows", "sandbox")
}

func stripCodexManagedRuntimeLayer(layer map[string]any) {
	delete(layer, shellEnvironmentPolicyKey)
	if !codexMultiAgentEnabled() {
		deleteNestedMapKey(layer, "features", "multi_agent")
	}
	if !codexMemoryEnabled() {
		deleteNestedMapKey(layer, "features", "memories")
		deleteNestedMapKey(layer, "memories", "generate_memories")
		deleteNestedMapKey(layer, "memories", "use_memories")
	}
	if skills, ok := layer["skills"].(map[string]any); ok {
		delete(skills, "config")
		if len(skills) == 0 {
			delete(layer, "skills")
		}
	}
}

func deleteNestedMapKey(layer map[string]any, table, key string) {
	nested, ok := layer[table].(map[string]any)
	if !ok {
		return
	}
	delete(nested, key)
	if len(nested) == 0 {
		delete(layer, table)
	}
}

func firstCodexSecurityNamespace(cfg map[string]any) string {
	if namespace := firstCodexSecurityNamespaceInLayer(cfg, ""); namespace != "" {
		return namespace
	}
	profiles, _ := cfg["profiles"].(map[string]any)
	names := sortedMapKeys(profiles)
	for _, name := range names {
		profile, ok := profiles[name].(map[string]any)
		if !ok {
			continue
		}
		if namespace := firstCodexSecurityNamespaceInLayer(profile, "profiles."+name+"."); namespace != "" {
			return namespace
		}
	}
	return ""
}

func firstCodexProjectManagedNamespace(cfg map[string]any) string {
	if namespace := firstCodexSecurityNamespace(cfg); namespace != "" {
		return namespace
	}
	if namespace := firstCodexManagedRuntimeNamespaceInLayer(cfg, ""); namespace != "" {
		return namespace
	}
	profiles, _ := cfg["profiles"].(map[string]any)
	for _, name := range sortedMapKeys(profiles) {
		profile, ok := profiles[name].(map[string]any)
		if !ok {
			continue
		}
		if namespace := firstCodexManagedRuntimeNamespaceInLayer(profile, "profiles."+name+"."); namespace != "" {
			return namespace
		}
	}
	return ""
}

func firstCodexManagedRuntimeNamespaceInLayer(layer map[string]any, prefix string) string {
	if _, ok := layer[shellEnvironmentPolicyKey]; ok {
		return prefix + shellEnvironmentPolicyKey
	}
	for _, path := range [][2]string{
		{"features", "multi_agent"},
		{"features", "memories"},
		{"memories", "generate_memories"},
		{"memories", "use_memories"},
		{"skills", "config"},
	} {
		if nested, ok := layer[path[0]].(map[string]any); ok {
			if _, exists := nested[path[1]]; exists {
				return prefix + path[0] + "." + path[1]
			}
		}
	}
	return ""
}

func firstCodexSecurityNamespaceInLayer(layer map[string]any, prefix string) string {
	for _, key := range codexSecurityRootKeys {
		if _, ok := layer[key]; ok {
			return prefix + key
		}
	}
	for _, path := range [][2]string{{"auto_review", "policy"}, {"features", "network_proxy"}, {"windows", "sandbox"}} {
		if nested, ok := layer[path[0]].(map[string]any); ok {
			if _, exists := nested[path[1]]; exists {
				return prefix + path[0] + "." + path[1]
			}
		}
	}
	return ""
}

func stripSharedCodexSkillRegistry(cfg map[string]any) {
	skills, ok := cfg["skills"].(map[string]any)
	if !ok {
		return
	}
	delete(skills, "config")
	if len(skills) == 0 {
		delete(cfg, "skills")
	}
}

func applyCodexManagedRuntimeSettings(cfg map[string]any, input CodexPermissionProfileConfigInput) error {
	features := ensureMap(cfg, "features")
	features["network_proxy"] = true
	return applyCodexManagedStateSettings(cfg, input.CodexHome, input.ShellEnvironmentIncludeOnly, input.DisabledRuntimeSkills, input.WorkspaceSkills)
}

func applyCodexManagedStateSettings(cfg map[string]any, codexHome string, shellEnvironmentIncludeOnly []string, disabledRuntimeSkills []RuntimeSkillRefForEnv, workspaceSkills []SkillContextForEnv) error {
	features := ensureMap(cfg, "features")
	if !codexMultiAgentEnabled() {
		features["multi_agent"] = false
	}
	if !codexMemoryEnabled() {
		features["memories"] = false
		memories := ensureMap(cfg, "memories")
		memories["generate_memories"] = false
		memories["use_memories"] = false
	}

	includeOnly := append([]string(nil), shellEnvironmentIncludeOnly...)
	sort.Slice(includeOnly, func(i, j int) bool { return strings.ToUpper(includeOnly[i]) < strings.ToUpper(includeOnly[j]) })
	cfg[shellEnvironmentPolicyKey] = map[string]any{
		"inherit":                 "all",
		"ignore_default_excludes": true,
		"include_only":            includeOnly,
	}

	paths, err := codexDisabledSkillPaths(codexHome, disabledRuntimeSkills, workspaceSkills)
	if err != nil {
		return fmt.Errorf("derive managed Codex skill config: %w", err)
	}
	if len(paths) > 0 {
		entries := make([]map[string]any, 0, len(paths))
		for _, path := range paths {
			entries = append(entries, map[string]any{"path": filepath.ToSlash(path), "enabled": false})
		}
		ensureMap(cfg, "skills")["config"] = entries
	}
	return nil
}

func codexDisabledSkillPaths(codexHome string, disabled []RuntimeSkillRefForEnv, workspaceSkills []SkillContextForEnv) ([]string, error) {
	paths := make([]string, 0, len(disabled))
	seen := make(map[string]struct{}, len(disabled))
	var home string
	for _, skill := range disabled {
		key, ok := cleanRuntimeSkillKey(skill.Key)
		if !ok {
			continue
		}
		var path string
		switch skill.Root {
		case "provider":
			if workspaceClaimsRuntimeSkill(strings.SplitN(key, "/", 2)[0], workspaceSkills) {
				continue
			}
			path = filepath.Join(codexHome, "skills", filepath.FromSlash(key), "SKILL.md")
		case "universal":
			if home == "" {
				var err error
				home, err = os.UserHomeDir()
				if err != nil {
					return nil, err
				}
			}
			path = filepath.Join(home, ".agents", "skills", filepath.FromSlash(key), "SKILL.md")
		default:
			continue
		}
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths, nil
}

func applyCodexManagedMCP(cfg map[string]any, raw json.RawMessage) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var parsed struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("parse mcp_config json: %w", err)
	}
	delete(cfg, "mcp_servers")
	if profiles, ok := cfg["profiles"].(map[string]any); ok {
		for _, value := range profiles {
			if profile, ok := value.(map[string]any); ok {
				delete(profile, "mcp_servers")
			}
		}
	}
	if len(parsed.MCPServers) == 0 {
		return nil
	}
	servers := make(map[string]any, len(parsed.MCPServers))
	for _, name := range sortedRawMessageKeys(parsed.MCPServers) {
		if !isCodexBareKey(name) {
			return fmt.Errorf("mcp server name %q must be ASCII alphanumeric / _ / -", name)
		}
		var server map[string]any
		if err := json.Unmarshal(parsed.MCPServers[name], &server); err != nil {
			return fmt.Errorf("mcp_servers.%s: %w", name, err)
		}
		if server == nil {
			return fmt.Errorf("mcp_servers.%s must be a JSON object", name)
		}
		servers[name] = normalizeCodexPermissionProfileMCPServer(server)
	}
	cfg["mcp_servers"] = servers
	return nil
}

func normalizeCodexPermissionProfileMCPServer(server map[string]any) map[string]any {
	_, hasURL := server["url"]
	_, hasCommand := server["command"]
	typ, _ := server["type"].(string)
	remote := strings.EqualFold(typ, "http") || (hasURL && !hasCommand)
	normalized := make(map[string]any, len(server)+1)
	for key, value := range server {
		switch key {
		case "tools", "prompts", "resources":
			continue
		case "type":
			if remote {
				continue
			}
		case "headers":
			if remote {
				if _, exists := server["http_headers"]; !exists {
					normalized["http_headers"] = value
				}
				continue
			}
		}
		normalized[key] = value
	}
	if remote {
		normalized["experimental_use_rmcp_client"] = true
	}
	return normalized
}

func isCodexBareKey(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func applyCodexPermissionProfile(cfg map[string]any, profileID, taskHome, taskTempDir string) {
	cfg["default_permissions"] = profileID
	cfg["approval_policy"] = map[string]any{"granular": map[string]any{
		"sandbox_approval":    false,
		"rules":               true,
		"mcp_elicitations":    true,
		"request_permissions": false,
		"skill_approval":      true,
	}}
	cfg["approvals_reviewer"] = "auto_review"
	cfg["permissions"] = map[string]any{profileID: map[string]any{
		"extends":         ":workspace",
		"workspace_roots": map[string]any{taskHome: true, taskTempDir: true},
		"filesystem":      map[string]any{":slash_tmp": "deny"},
		"network": map[string]any{
			"enabled":             true,
			"allow_local_binding": true,
			"mode":                "full",
			"domains":             map[string]any{"*": "allow"},
		},
	}}
}

func validateCodexPermissionProfileConfig(data []byte, expected CodexPermissionProfileConfigResult) error {
	cfg, err := decodeCodexConfig(data)
	if err != nil {
		return fmt.Errorf("round-trip Codex permission-profile config: %w", err)
	}
	if namespace := firstUnexpectedCodexSecurityNamespace(cfg); namespace != "" {
		return fmt.Errorf("validate Codex permission-profile config: unexpected security owner %s", namespace)
	}
	if cfg["default_permissions"] != expected.ProfileID || cfg["approvals_reviewer"] != "auto_review" {
		return errors.New("validate Codex permission-profile config: active profile or reviewer mismatch")
	}
	approval, ok := nestedMap(cfg, "approval_policy", "granular")
	if !ok || !mapHasExactBooleans(approval, map[string]bool{
		"sandbox_approval": false, "rules": true, "mcp_elicitations": true,
		"request_permissions": false, "skill_approval": true,
	}) {
		return errors.New("validate Codex permission-profile config: granular approval policy mismatch")
	}
	permissions, ok := cfg["permissions"].(map[string]any)
	if !ok || len(permissions) != 1 {
		return errors.New("validate Codex permission-profile config: permission profile owner is not unique")
	}
	profile, ok := permissions[expected.ProfileID].(map[string]any)
	if !ok || profile["extends"] != ":workspace" {
		return errors.New("validate Codex permission-profile config: managed profile mismatch")
	}
	roots, ok := profile["workspace_roots"].(map[string]any)
	if !ok || len(roots) != 2 || roots[expected.TaskHome] != true || roots[expected.TaskTempDir] != true {
		return errors.New("validate Codex permission-profile config: writable roots mismatch")
	}
	filesystem, ok := profile["filesystem"].(map[string]any)
	if !ok || len(filesystem) != 1 || filesystem[":slash_tmp"] != "deny" {
		return errors.New("validate Codex permission-profile config: filesystem policy mismatch")
	}
	network, ok := profile["network"].(map[string]any)
	if !ok || network["enabled"] != true || network["allow_local_binding"] != true || network["mode"] != "full" {
		return errors.New("validate Codex permission-profile config: network policy mismatch")
	}
	domains, ok := network["domains"].(map[string]any)
	if !ok || len(domains) != 1 || domains["*"] != "allow" {
		return errors.New("validate Codex permission-profile config: network domains mismatch")
	}
	features, ok := cfg["features"].(map[string]any)
	if !ok || features["network_proxy"] != true {
		return errors.New("validate Codex permission-profile config: network proxy is not enabled")
	}
	if autoReview, ok := cfg["auto_review"].(map[string]any); ok {
		if _, exists := autoReview["policy"]; exists {
			return errors.New("validate Codex permission-profile config: auto_review.policy is not daemon-owned")
		}
	}
	return nil
}

func firstUnexpectedCodexSecurityNamespace(cfg map[string]any) string {
	for _, key := range []string{"profile", "sandbox_mode", "sandbox_permissions", "sandbox_workspace_write"} {
		if _, ok := cfg[key]; ok {
			return key
		}
	}
	profiles, _ := cfg["profiles"].(map[string]any)
	for _, name := range sortedMapKeys(profiles) {
		profile, ok := profiles[name].(map[string]any)
		if !ok {
			continue
		}
		if namespace := firstCodexSecurityNamespaceInLayer(profile, "profiles."+name+"."); namespace != "" {
			return namespace
		}
	}
	return ""
}

func mapHasExactBooleans(actual map[string]any, expected map[string]bool) bool {
	if len(actual) != len(expected) {
		return false
	}
	for key, value := range expected {
		if actual[key] != value {
			return false
		}
	}
	return true
}

func nestedMap(root map[string]any, keys ...string) (map[string]any, bool) {
	current := root
	for _, key := range keys {
		value, ok := current[key].(map[string]any)
		if !ok {
			return nil, false
		}
		current = value
	}
	return current, true
}

func ensureMap(root map[string]any, key string) map[string]any {
	if value, ok := root[key].(map[string]any); ok {
		return value
	}
	value := make(map[string]any)
	root[key] = value
	return value
}

func sortedMapKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedRawMessageKeys(values map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func atomicReplaceCodexConfig(path string, data []byte) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("publish Codex permission-profile config: destination path is required")
	}
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".multica-config-*.toml")
	if err != nil {
		return fmt.Errorf("stage Codex permission-profile config: %w", err)
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	ok := false
	defer func() {
		if !ok {
			_ = file.Close()
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		return fmt.Errorf("secure staged Codex permission-profile config: %w", err)
	}
	if _, err := file.Write(data); err != nil {
		return fmt.Errorf("write staged Codex permission-profile config: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync staged Codex permission-profile config: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close staged Codex permission-profile config: %w", err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("publish Codex permission-profile config: %w", err)
	}
	ok = true
	// Rename is the commit point: never report a transaction failure after the
	// old file has been atomically replaced. Directory sync is a best-effort
	// crash-durability enhancement; file.Sync above already proves the bytes
	// were written before commit.
	if directory, err := os.Open(dir); err == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}
