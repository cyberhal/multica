package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ClaudeSRTVerifiedVersion is the Claude Code generation whose state,
// permission, settings, MCP and background-agent capabilities were censused
// for the initial external-SRT adapter.
const ClaudeSRTVerifiedVersion = "2.1.212"

const claudeSRTCapabilityProbeTimeout = 5 * time.Second

// ClaudeSRTPolicy is an immutable proof that the selected Claude executable
// exposes the CLI controls required to keep Anthropic SRT as the sole OS
// sandbox and Claude in unrestricted non-interactive mode.
type ClaudeSRTPolicy struct {
	executablePath string
	cliVersion     string
	executableHash [sha256.Size]byte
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
	if !cfg.RuntimeProcessLauncher.externalSandboxSelected() {
		return "", errors.New("Claude SRT policy requires a selected non-direct runtime process launcher")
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
	if err := validateClaudeSRTEnvironment(cfg.Env); err != nil {
		return "", err
	}
	if err := validateClaudeSRTControlPath("settings", opts.ClaudeSettingsPath); err != nil {
		return "", err
	}
	if err := validateClaudeSRTImmutableFile("settings", opts.ClaudeSettingsPath); err != nil {
		return "", err
	}
	if err := validateClaudeSRTSettings(opts.ClaudeSettingsPath); err != nil {
		return "", err
	}
	managedMCP := hasManagedMcpConfig(opts.McpConfig)
	if managedMCP {
		if err := validateClaudeSRTControlPath("MCP config", opts.ClaudeMCPConfigPath); err != nil {
			return "", err
		}
		if filepath.Dir(opts.ClaudeMCPConfigPath) != filepath.Dir(opts.ClaudeSettingsPath) {
			return "", errors.New("Claude SRT settings and MCP config must share one daemon-owned control directory")
		}
	} else if strings.TrimSpace(opts.ClaudeMCPConfigPath) != "" {
		return "", errors.New("Claude SRT MCP config path is set without a managed MCP configuration")
	}
	if err := rejectClaudeSRTArgs("fixed", opts.ExtraArgs); err != nil {
		return "", err
	}
	if err := rejectClaudeSRTArgs("custom", opts.CustomArgs); err != nil {
		return "", err
	}
	return p.executablePath, nil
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

func validateClaudeSRTEnvironment(env map[string]string) error {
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

func validateClaudeSRTControlPath(label, path string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("Claude SRT %s path is missing", label)
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("Claude SRT %s path must be an absolute clean path", label)
	}
	return nil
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
