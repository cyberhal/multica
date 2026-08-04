package agent

import (
	"bytes"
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

	"github.com/multica-ai/multica/server/pkg/sandbox"
)

// ClaudeSRTVerifiedVersion is the Claude Code generation whose state,
// permission, settings, MCP and background-agent capabilities were censused
// for the initial external-SRT adapter.
const ClaudeSRTVerifiedVersion = "2.1.212"

const claudeSRTCapabilityProbeTimeout = 5 * time.Second

const claudeSRTEffectivePolicyRequestID = "multica-srt-policy"

const claudeSRTDebugEvidenceLimit = 1 << 20

const (
	// ClaudeSRTSettingsFilename and ClaudeSRTMCPFilename are the only
	// provider-control artifact names accepted inside TaskPaths.ControlDir.
	ClaudeSRTSettingsFilename = "claude-srt-settings.json"
	ClaudeSRTMCPFilename      = "claude-srt-mcp.json"
)

// ClaudeSRTPolicy is an immutable proof that the selected Claude executable
// exposes the CLI controls required to keep Anthropic SRT as the sole OS
// sandbox and Claude in unrestricted non-interactive mode.
type ClaudeSRTPolicy struct {
	executablePath string
	cliVersion     string
	executableHash [sha256.Size]byte
}

// ClaudeSRTTaskState binds Claude's provider projection to the exact
// daemon-materialized TaskPaths snapshot. Its fields are private so callers
// cannot synthesize a matching-looking path set without validation.
type ClaudeSRTTaskState struct {
	paths          sandbox.TaskPaths
	configDir      string
	settingsPath   string
	mcpConfigPath  string
	settingsInfo   os.FileInfo
	settingsSHA256 [sha256.Size]byte
}

// NewClaudeSRTTaskState captures the immutable provider-control identity after
// the daemon has materialized TaskPaths and written Claude's settings file.
func NewClaudeSRTTaskState(paths sandbox.TaskPaths, configDir, settingsPath, mcpConfigPath string) (*ClaudeSRTTaskState, error) {
	if paths.WorkDir() == "" || paths.TaskHome() == "" || paths.TaskTemp() == "" ||
		paths.ControlDir() == "" || paths.TaskStateDir() == "" {
		return nil, errors.New("Claude SRT task state requires materialized TaskPaths")
	}
	if err := validateClaudeSRTNoSymlinkComponents("config directory", configDir, false); err != nil {
		return nil, err
	}
	expectedConfigDir := paths.TaskStateDir()
	if issueStateDir, ok := paths.IssueStateDir(); ok {
		expectedConfigDir = issueStateDir
	}
	if configDir != expectedConfigDir {
		return nil, fmt.Errorf("Claude SRT config directory %q does not match TaskPaths state %q", configDir, expectedConfigDir)
	}
	if err := validateClaudeSRTBoundControlPath("settings", settingsPath, paths.ControlDir(), ClaudeSRTSettingsFilename, false); err != nil {
		return nil, err
	}
	if err := validateClaudeSRTBoundControlPath("MCP config", mcpConfigPath, paths.ControlDir(), ClaudeSRTMCPFilename, true); err != nil {
		return nil, err
	}
	if err := validateClaudeSRTImmutableFile("settings", settingsPath); err != nil {
		return nil, err
	}
	if err := validateClaudeSRTSettings(settingsPath); err != nil {
		return nil, err
	}
	settingsInfo, err := os.Lstat(settingsPath)
	if err != nil {
		return nil, fmt.Errorf("stat Claude SRT settings identity: %w", err)
	}
	settingsHash, err := hashClaudeSRTExecutable(settingsPath)
	if err != nil {
		return nil, fmt.Errorf("hash Claude SRT settings identity: %w", err)
	}
	return &ClaudeSRTTaskState{
		paths:          paths,
		configDir:      configDir,
		settingsPath:   settingsPath,
		mcpConfigPath:  mcpConfigPath,
		settingsInfo:   settingsInfo,
		settingsSHA256: settingsHash,
	}, nil
}

func (s *ClaudeSRTTaskState) validate(cwd string, env map[string]string, settingsPath, mcpConfigPath string) error {
	if s == nil || s.settingsInfo == nil {
		return errors.New("Claude SRT task state snapshot is missing")
	}
	canonicalCWD, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return fmt.Errorf("resolve Claude SRT cwd: %w", err)
	}
	canonicalCWD, err = filepath.Abs(canonicalCWD)
	if err != nil {
		return fmt.Errorf("canonicalize Claude SRT cwd: %w", err)
	}
	if canonicalCWD != s.paths.WorkDir() {
		return fmt.Errorf("Claude SRT cwd %q does not match TaskPaths WorkDir %q", canonicalCWD, s.paths.WorkDir())
	}
	if settingsPath != s.settingsPath || mcpConfigPath != s.mcpConfigPath {
		return errors.New("Claude SRT control paths do not match the daemon task-state snapshot")
	}
	if err := validateClaudeSRTBoundControlPath("settings", settingsPath, s.paths.ControlDir(), ClaudeSRTSettingsFilename, false); err != nil {
		return err
	}
	if err := validateClaudeSRTBoundControlPath("MCP config", mcpConfigPath, s.paths.ControlDir(), ClaudeSRTMCPFilename, true); err != nil {
		return err
	}
	if err := validateClaudeSRTEnvironmentForTaskPaths(env, s); err != nil {
		return err
	}
	currentInfo, err := os.Lstat(settingsPath)
	if err != nil {
		return fmt.Errorf("stat Claude SRT settings identity: %w", err)
	}
	if !os.SameFile(s.settingsInfo, currentInfo) {
		return errors.New("Claude SRT settings identity changed after daemon materialization")
	}
	currentHash, err := hashClaudeSRTExecutable(settingsPath)
	if err != nil {
		return fmt.Errorf("revalidate Claude SRT settings identity: %w", err)
	}
	if currentHash != s.settingsSHA256 {
		return errors.New("Claude SRT settings content changed after daemon materialization")
	}
	return validateClaudeSRTSettings(settingsPath)
}

func validateClaudeSRTEnvironmentForTaskPaths(env map[string]string, state *ClaudeSRTTaskState) error {
	home := state.paths.TaskHome()
	temp := state.paths.TaskTemp()
	expected := map[string]string{
		"HOME":               home,
		"XDG_CACHE_HOME":     filepath.Join(home, ".cache"),
		"XDG_CONFIG_HOME":    filepath.Join(home, ".config"),
		"XDG_DATA_HOME":      filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME":     filepath.Join(home, ".local", "state"),
		"XDG_RUNTIME_DIR":    temp,
		"TMPDIR":             temp,
		"TMP":                temp,
		"TEMP":               temp,
		"CLAUDE_CODE_TMPDIR": temp,
		"CLAUDE_CONFIG_DIR":  state.configDir,
	}
	for key, want := range expected {
		if env[key] != want {
			return fmt.Errorf("Claude SRT managed environment %s=%q does not match task-state snapshot %q", key, env[key], want)
		}
	}
	return validateClaudeSRTEnvironment(env)
}

func validateClaudeSRTBoundControlPath(label, path, controlDir, filename string, leafMayNotExist bool) error {
	if err := validateClaudeSRTNoSymlinkComponents(label, path, leafMayNotExist); err != nil {
		return err
	}
	if filepath.Dir(path) != controlDir || filepath.Base(path) != filename {
		return fmt.Errorf("Claude SRT %s path %q is not the daemon TaskPaths ControlDir artifact %q", label, path, filepath.Join(controlDir, filename))
	}
	return nil
}

func validateClaudeSRTNoSymlinkComponents(label, path string, leafMayNotExist bool) error {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("Claude SRT %s path must be absolute and clean", label)
	}
	volume := filepath.VolumeName(path)
	remainder := strings.TrimPrefix(path[len(volume):], string(filepath.Separator))
	current := volume + string(filepath.Separator)
	parts := strings.Split(remainder, string(filepath.Separator))
	for index, part := range parts {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) && leafMayNotExist && index == len(parts)-1 {
			return nil
		}
		if err != nil {
			return fmt.Errorf("inspect Claude SRT %s path component %q: %w", label, current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("Claude SRT %s path has symlink component %q", label, current)
		}
	}
	return nil
}

// ProbeClaudeSRTCapability validates the supported 2.x generation and its
// documented command surface without contacting an account or submitting a
// prompt. The returned policy is tied to the resolved executable path.
func ProbeClaudeSRTCapability(ctx context.Context, executablePath, cliVersion string) (*ClaudeSRTPolicy, error) {
	version, err := parseSemver(cliVersion)
	if err != nil {
		return nil, fmt.Errorf("Claude SRT capability: parse CLI version %q: %w", cliVersion, err)
	}
	minimum, _ := parseSemver(ClaudeSRTVerifiedVersion)
	if version != minimum {
		return nil, fmt.Errorf("Claude SRT capability supports only verified Claude Code %s; detected %q", ClaudeSRTVerifiedVersion, cliVersion)
	}
	if strings.TrimSpace(executablePath) == "" {
		return nil, errors.New("Claude SRT capability: executable path is empty")
	}
	resolved, err := exec.LookPath(executablePath)
	if err != nil {
		return nil, fmt.Errorf("Claude SRT capability: resolve executable %q: %w", executablePath, err)
	}
	resolved, err = filepath.EvalSymlinks(resolved)
	if err != nil {
		return nil, fmt.Errorf("Claude SRT capability: resolve executable symlinks: %w", err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return nil, fmt.Errorf("Claude SRT capability: canonicalize executable: %w", err)
	}
	beforeHash, err := hashClaudeSRTExecutable(resolved)
	if err != nil {
		return nil, fmt.Errorf("Claude SRT capability: hash executable: %w", err)
	}

	probeCtx, cancel := context.WithTimeout(ctx, claudeSRTCapabilityProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, resolved, "--help")
	hideAgentWindow(cmd)
	cmd.WaitDelay = 2 * time.Second
	output, err := cmd.CombinedOutput()
	if err != nil {
		if probeCtx.Err() != nil {
			return nil, fmt.Errorf("Claude SRT capability probe timed out: %w", probeCtx.Err())
		}
		return nil, fmt.Errorf("Claude SRT capability probe failed: %w", err)
	}
	for _, required := range [][]byte{
		[]byte("--permission-mode"),
		[]byte("bypassPermissions"),
		[]byte("--settings"),
		[]byte("--setting-sources"),
		[]byte("--mcp-config"),
		[]byte("--strict-mcp-config"),
		[]byte("--bg"),
		[]byte("--background"),
	} {
		if !bytes.Contains(output, required) {
			return nil, fmt.Errorf("Claude SRT capability probe missing required option %q", required)
		}
	}
	afterHash, err := hashClaudeSRTExecutable(resolved)
	if err != nil {
		return nil, fmt.Errorf("Claude SRT capability: re-hash executable: %w", err)
	}
	if beforeHash != afterHash {
		return nil, errors.New("Claude SRT executable changed during capability probe")
	}
	return &ClaudeSRTPolicy{
		executablePath: filepath.Clean(resolved),
		cliVersion:     strings.TrimSpace(cliVersion),
		executableHash: beforeHash,
	}, nil
}

func (p *ClaudeSRTPolicy) validate(cfg Config, opts ExecOptions) (string, error) {
	if p == nil || p.executablePath == "" || p.cliVersion == "" {
		return "", errors.New("Claude SRT policy is invalid")
	}
	if !cfg.RuntimeProcessLauncher.isExternalSandbox() {
		return "", errors.New("Claude SRT policy requires an ExternalSandboxRuntimeProcessLauncher")
	}
	if !cfg.RuntimeProcessLauncher.enforcesRuntimeExecutableIdentity() {
		return "", errors.New("Claude SRT policy requires final-spawn executable identity enforcement")
	}
	if opts.ClaudeSRTTaskState == nil {
		return "", errors.New("Claude SRT policy requires a daemon-materialized task-state snapshot")
	}
	binding, ok := cfg.RuntimeProcessLauncher.externalSandboxRuntimeBinding()
	if !ok || binding.WorkDir != opts.ClaudeSRTTaskState.paths.WorkDir() || binding.ControlDir != opts.ClaudeSRTTaskState.paths.ControlDir() {
		return "", errors.New("Claude SRT task-state snapshot does not match the selected external sandbox policy")
	}
	if strings.TrimSpace(cfg.CLIVersion) != p.cliVersion {
		return "", fmt.Errorf("Claude SRT capability version changed after probe: probed %q, configured %q", p.cliVersion, cfg.CLIVersion)
	}
	currentHash, err := hashClaudeSRTExecutable(p.executablePath)
	if err != nil {
		return "", fmt.Errorf("Claude SRT capability: revalidate executable: %w", err)
	}
	if currentHash != p.executableHash {
		return "", errors.New("Claude SRT executable changed after capability probe")
	}
	if err := opts.ClaudeSRTTaskState.validate(opts.Cwd, cfg.Env, opts.ClaudeSettingsPath, opts.ClaudeMCPConfigPath); err != nil {
		return "", err
	}
	managedMCP := hasManagedMcpConfig(opts.McpConfig)
	if managedMCP {
		if _, err := os.Lstat(opts.ClaudeMCPConfigPath); !os.IsNotExist(err) {
			if err == nil {
				return "", errors.New("Claude SRT managed MCP destination already exists before materialization")
			}
			return "", fmt.Errorf("inspect Claude SRT managed MCP destination: %w", err)
		}
	}
	if err := rejectClaudeSRTArgs("fixed", opts.ExtraArgs); err != nil {
		return "", err
	}
	if err := rejectClaudeSRTArgs("custom", opts.CustomArgs); err != nil {
		return "", err
	}
	return p.executablePath, nil
}

func (p *ClaudeSRTPolicy) runtimeExecutableIdentity() *RuntimeExecutableIdentity {
	return &RuntimeExecutableIdentity{
		CanonicalPath: p.executablePath,
		SHA256:        hex.EncodeToString(p.executableHash[:]),
	}
}

func (s *ClaudeSRTTaskState) tempDir() string { return s.paths.TaskTemp() }

func validateClaudeSRTManagedMCP(state *ClaudeSRTTaskState, path string, expected json.RawMessage) error {
	if state == nil || path != state.mcpConfigPath {
		return errors.New("Claude SRT managed MCP path does not match task-state snapshot")
	}
	if err := validateClaudeSRTBoundControlPath("MCP config", path, state.paths.ControlDir(), ClaudeSRTMCPFilename, false); err != nil {
		return err
	}
	if err := validateClaudeSRTImmutableFile("MCP config", path); err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read Claude SRT managed MCP config: %w", err)
	}
	if !bytes.Equal(data, expected) {
		return errors.New("Claude SRT managed MCP config does not match daemon snapshot")
	}
	return nil
}

func claudeSRTEffectiveProbeArgs(opts ExecOptions) []string {
	return []string{
		"-p",
		"--output-format", "stream-json",
		"--input-format", "stream-json",
		"--verbose",
		"--permission-mode", "bypassPermissions",
		"--settings", opts.ClaudeSettingsPath,
		"--setting-sources", "",
	}
}

func hashClaudeSRTExecutable(path string) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := os.Open(path)
	if err != nil {
		return digest, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return digest, err
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return digest, errors.New("executable is not a regular file")
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return digest, err
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

func validateClaudeSRTEffectivePolicyEvidence(output, debugLog []byte) error {
	lines := bytes.Split(output, []byte{'\n'})
	matched := false
	for _, line := range lines {
		var response struct {
			Type     string `json:"type"`
			Response struct {
				Subtype   string `json:"subtype"`
				RequestID string `json:"request_id"`
				Error     string `json:"error"`
				Response  struct {
					Mode string `json:"mode"`
				} `json:"response"`
			} `json:"response"`
		}
		if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &response) != nil {
			continue
		}
		if response.Type != "control_response" || response.Response.RequestID != claudeSRTEffectivePolicyRequestID {
			continue
		}
		matched = true
		if response.Response.Subtype != "success" || response.Response.Response.Mode != "bypassPermissions" {
			detail := strings.TrimSpace(response.Response.Error)
			if detail == "" {
				detail = "effective mode was not bypassPermissions"
			}
			return fmt.Errorf("Claude SRT effective bypassPermissions proof failed: %s", detail)
		}
		break
	}
	if !matched {
		return errors.New("Claude SRT effective bypassPermissions proof is missing")
	}

	if !bytes.Contains(debugLog, []byte("MDM settings load completed")) {
		return errors.New("Claude SRT managed-policy proof is missing the MDM census")
	}
	for _, forbidden := range []struct {
		marker []byte
		label  string
	}{
		{marker: []byte("MDM settings found:"), label: "MDM settings"},
		{marker: []byte("Remote settings:"), label: "remote managed settings"},
		{marker: []byte("policyHelper applied"), label: "policyHelper managed settings"},
	} {
		if bytes.Contains(debugLog, forbidden.marker) {
			return fmt.Errorf("Claude SRT refuses %s because it can override unrestricted/no-native-sandbox policy", forbidden.label)
		}
	}
	return nil
}

func verifyClaudeSRTEffectivePolicy(
	ctx context.Context,
	launcher RuntimeProcessLauncher,
	executable string,
	executableIdentity *RuntimeExecutableIdentity,
	cwd string,
	env, args []string,
	tempDir string,
) (retErr error) {
	if err := validateClaudeSRTManagedSettingsFiles(claudeSRTManagedSettingsPaths(runtime.GOOS)); err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, claudeSRTCapabilityProbeTimeout)
	defer cancel()

	debugFile, err := os.CreateTemp(tempDir, ".multica-claude-srt-policy-*.log")
	if err != nil {
		return fmt.Errorf("create Claude SRT policy evidence: %w", err)
	}
	debugPath := debugFile.Name()
	if closeErr := debugFile.Close(); closeErr != nil {
		_ = os.Remove(debugPath)
		return fmt.Errorf("close Claude SRT policy evidence: %w", closeErr)
	}
	defer os.Remove(debugPath)

	probeArgs := append([]string(nil), args...)
	probeArgs = append(probeArgs, "--no-session-persistence", "--debug-file", debugPath)
	request := fmt.Sprintf(`{"type":"control_request","request_id":%q,"request":{"subtype":"set_permission_mode","mode":"bypassPermissions"}}`+"\n", claudeSRTEffectivePolicyRequestID)
	process, err := launcher.Prepare(probeCtx, RuntimeProcessSpec{
		Executable:         executable,
		ExecutableIdentity: executableIdentity,
		Args:               probeArgs,
		Dir:                cwd,
		Env:                append([]string(nil), env...),
		Termination: TerminationPolicy{
			Mode:      TerminationImmediateTreeKill,
			WaitDelay: 2 * time.Second,
		},
	})
	if err != nil {
		return fmt.Errorf("prepare Claude SRT effective-policy probe: %w", err)
	}
	cleanup := newRuntimeProcessCleanup("Claude SRT effective-policy probe", process)
	defer func() {
		retErr = finishRuntimeProcessOnReturn(cleanup, retErr)
	}()
	stdin, err := process.StdinPipe()
	if err != nil {
		return fmt.Errorf("Claude SRT effective-policy probe stdin: %w", err)
	}
	stdout, err := process.StdoutPipe()
	if err != nil {
		return fmt.Errorf("Claude SRT effective-policy probe stdout: %w", err)
	}
	stderr := newStderrTail(io.Discard, agentStderrTailBytes)
	if err := process.SetStderr(stderr); err != nil {
		return fmt.Errorf("Claude SRT effective-policy probe stderr: %w", err)
	}
	if err := process.Start(probeCtx); err != nil {
		return fmt.Errorf("start Claude SRT effective-policy probe: %w", err)
	}
	if _, err := io.WriteString(stdin, request); err != nil {
		return fmt.Errorf("write Claude SRT effective-policy request: %w", err)
	}
	if err := stdin.Close(); err != nil {
		return fmt.Errorf("close Claude SRT effective-policy request: %w", err)
	}
	type probeReadResult struct {
		output []byte
		err    error
	}
	readDone := make(chan probeReadResult, 1)
	waitDone := make(chan error, 1)
	go func() {
		output, readErr := io.ReadAll(io.LimitReader(stdout, claudeSRTDebugEvidenceLimit+1))
		readDone <- probeReadResult{output: output, err: readErr}
	}()
	go func() {
		waitDone <- process.Wait()
	}()

	var output []byte
	for readDone != nil || waitDone != nil {
		select {
		case result := <-readDone:
			readDone = nil
			output = result.output
			if result.err != nil {
				return fmt.Errorf("read Claude SRT effective-policy response: %w", result.err)
			}
		case waitErr := <-waitDone:
			waitDone = nil
			if waitErr != nil {
				if probeCtx.Err() != nil {
					return fmt.Errorf("Claude SRT effective-policy probe timed out: %w", probeCtx.Err())
				}
				message := withAgentStderr(
					fmt.Sprintf("Claude SRT effective-policy probe failed: %v", waitErr),
					"claude policy probe",
					sanitizeAgentDiagnostic(stderr.Tail()),
				)
				return errors.New(message)
			}
		case <-probeCtx.Done():
			terminateCtx, terminateCancel := context.WithTimeout(context.Background(), 2*time.Second)
			cleanup.Record("terminate after timeout", process.Terminate(terminateCtx))
			terminateCancel()
			return fmt.Errorf("Claude SRT effective-policy probe timed out: %w", probeCtx.Err())
		}
	}
	if len(output) > claudeSRTDebugEvidenceLimit {
		return fmt.Errorf("Claude SRT effective-policy response exceeds %d bytes", claudeSRTDebugEvidenceLimit)
	}
	info, err := os.Lstat(debugPath)
	if err != nil {
		return fmt.Errorf("stat Claude SRT policy evidence: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("Claude SRT policy evidence is not a regular non-symlink file")
	}
	if info.Size() > claudeSRTDebugEvidenceLimit {
		return fmt.Errorf("Claude SRT policy evidence exceeds %d bytes", claudeSRTDebugEvidenceLimit)
	}
	debugLog, err := os.ReadFile(debugPath)
	if err != nil {
		return fmt.Errorf("read Claude SRT policy evidence: %w", err)
	}
	return validateClaudeSRTEffectivePolicyEvidence(output, debugLog)
}

func claudeSRTManagedSettingsPaths(goos string) []string {
	switch goos {
	case "darwin":
		root := filepath.Join(string(filepath.Separator), "Library", "Application Support", "ClaudeCode")
		return []string{filepath.Join(root, "managed-settings.json"), filepath.Join(root, "managed-settings.d")}
	case "linux":
		root := filepath.Join(string(filepath.Separator), "etc", "claude-code")
		return []string{filepath.Join(root, "managed-settings.json"), filepath.Join(root, "managed-settings.d")}
	default:
		return nil
	}
}

func validateClaudeSRTManagedSettingsFiles(paths []string) error {
	for _, path := range paths {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect Claude managed settings path %q: %w", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("Claude SRT refuses symlinked managed settings path %q", path)
		}
		if filepath.Base(path) != "managed-settings.d" {
			return fmt.Errorf("Claude SRT refuses managed settings at %q", path)
		}
		if !info.IsDir() {
			return fmt.Errorf("Claude SRT refuses non-directory managed settings fragments path %q", path)
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return fmt.Errorf("inspect Claude managed settings directory %q: %w", path, err)
		}
		if len(entries) > 0 {
			return fmt.Errorf("Claude SRT refuses managed settings directory %q because its effective policy can override the task", path)
		}
	}
	return nil
}

func validateClaudeSRTEnvironment(env map[string]string) error {
	for _, forbidden := range claudeSRTPolicyOverrideEnvironment {
		if _, ok := env[forbidden]; ok {
			return fmt.Errorf("Claude SRT managed environment forbids %s", forbidden)
		}
	}
	required := map[string]string{
		"HOME":                      "",
		"XDG_CACHE_HOME":            "",
		"XDG_CONFIG_HOME":           "",
		"XDG_DATA_HOME":             "",
		"XDG_STATE_HOME":            "",
		"XDG_RUNTIME_DIR":           "",
		"TMPDIR":                    "",
		"TMP":                       "",
		"TEMP":                      "",
		"CLAUDE_CODE_TMPDIR":        "",
		"CLAUDE_CONFIG_DIR":         "",
		"IS_SANDBOX":                "1",
		"CLAUDE_CODE_FORCE_SANDBOX": "0",
	}
	for key, exact := range required {
		value, ok := env[key]
		if !ok || strings.TrimSpace(value) == "" {
			return fmt.Errorf("Claude SRT managed environment is missing %s", key)
		}
		if exact != "" && value != exact {
			return fmt.Errorf("Claude SRT managed environment %s must be %q", key, exact)
		}
		if exact == "" && (!filepath.IsAbs(value) || filepath.Clean(value) != value) {
			return fmt.Errorf("Claude SRT managed environment %s must be an absolute clean path", key)
		}
	}
	return nil
}

var claudeSRTPolicyOverrideEnvironment = []string{
	"CLAUDE_CODE_MANAGED_SETTINGS_PATH",
	"CLAUDE_CODE_REMOTE_SETTINGS_PATH",
	"CLAUDE_CODE_MOCK_REMOTE_SETTINGS",
	"CLAUDE_CODE_SAFE_MODE",
}

func stripClaudeSRTPolicyOverrideEnvironment(env []string) []string {
	forbidden := make(map[string]struct{}, len(claudeSRTPolicyOverrideEnvironment))
	for _, name := range claudeSRTPolicyOverrideEnvironment {
		forbidden[strings.ToUpper(name)] = struct{}{}
	}
	result := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, drop := forbidden[strings.ToUpper(name)]; drop {
			continue
		}
		result = append(result, entry)
	}
	return result
}

func validateClaudeSRTImmutableFile(label, path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("Claude SRT %s file: %w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("Claude SRT %s file must be a regular non-symlink", label)
	}
	if info.Mode().Perm()&0o222 != 0 {
		return fmt.Errorf("Claude SRT %s file must be read-only", label)
	}
	return nil
}

func validateClaudeSRTSettings(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read Claude SRT settings: %w", err)
	}
	var settings struct {
		Sandbox struct {
			Enabled *bool `json:"enabled"`
		} `json:"sandbox"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return fmt.Errorf("parse Claude SRT settings: %w", err)
	}
	if settings.Sandbox.Enabled == nil || *settings.Sandbox.Enabled {
		return errors.New("Claude SRT settings must explicitly disable Claude's native sandbox")
	}
	return nil
}

var claudeSRTForbiddenArgs = map[string]struct{}{
	"--permission-mode":                    {},
	"--dangerously-skip-permissions":       {},
	"--allow-dangerously-skip-permissions": {},
	"--settings":                           {},
	"--setting-sources":                    {},
	"--mcp-config":                         {},
	"--strict-mcp-config":                  {},
	"--bg":                                 {},
	"--background":                         {},
	"--bare":                               {},
	"--safe-mode":                          {},
	"--sandbox":                            {},
	"--no-sandbox":                         {},
	"--remote-control":                     {},
	"--tmux":                               {},
	"--worktree":                           {},
}

func rejectClaudeSRTArgs(owner string, args []string) error {
	for _, raw := range args {
		arg := unshellQuoteArg(raw)
		flag := arg
		if index := strings.IndexByte(flag, '='); index >= 0 {
			flag = flag[:index]
		}
		if _, forbidden := claudeSRTForbiddenArgs[flag]; forbidden {
			return fmt.Errorf("Claude SRT rejects %s argument %q because the daemon owns permission, settings, MCP, sandbox and top-level lifecycle policy", owner, flag)
		}
	}
	return nil
}
