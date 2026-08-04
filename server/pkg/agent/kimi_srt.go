package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	kimiSRTPackageName                  = "@moonshot-ai/kimi-code"
	kimiSRTSupportedVersion             = "0.29.2"
	kimiSRTExecutableRelativePath       = "dist/main.mjs"
	kimiSRTExecutableSHA256             = "2ee6e2f15d68bffdce532d1c8e50f8d40e0230090b3a0dd1dbcdb7c29bf532db"
	kimiSRTExecutableSize         int64 = 18_283_537
	kimiSRTManifestMaxBytes       int64 = 64 << 10
	kimiSRTAgentName                    = "Kimi Code CLI"
	kimiSRTStateEnv                     = "KIMI_CODE_HOME"
)

// KimiSRTCapability is a filesystem-derived identity for the one Kimi Code
// package generation whose SRT behavior has been verified. Its fields are
// intentionally private: a caller-supplied version string is not capability
// evidence.
type KimiSRTCapability struct {
	executablePath        string
	executableDigest      [sha256.Size]byte
	executableSize        int64
	packageManifestPath   string
	packageManifestDigest [sha256.Size]byte
	valid                 bool
}

// ExecutablePath returns the canonical executable bound by the probe.
func (c KimiSRTCapability) ExecutablePath() string { return c.executablePath }

// Version returns the exact package version pinned by this capability.
func (c KimiSRTCapability) Version() string {
	if !c.valid {
		return ""
	}
	return kimiSRTSupportedVersion
}

func (c KimiSRTCapability) runtimeExecutableIdentity() *RuntimeExecutableIdentity {
	if !c.valid {
		return nil
	}
	return &RuntimeExecutableIdentity{
		CanonicalPath: c.executablePath,
		SHA256:        hex.EncodeToString(c.executableDigest[:]),
	}
}

// ProbeKimiSRTCapability resolves the real executable and proves that it is
// the official @moonshot-ai/kimi-code@0.29.2 npm entrypoint whose content was
// audited for this adapter. It never executes the provider.
func ProbeKimiSRTCapability(executablePath string) (KimiSRTCapability, error) {
	expectedDigest, err := decodeKimiSRTDigest(kimiSRTExecutableSHA256)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("decode pinned Kimi Code executable digest: %w", err)
	}
	return probeKimiSRTCapability(executablePath, expectedDigest, kimiSRTExecutableSize)
}

// KimiSRTRuntimePolicy is an immutable capability snapshot for the pinned
// Kimi Code generation. Construction binds the probed package executable to
// the exact daemon-prepared state root; launch re-verifies both before model
// input can be submitted.
type KimiSRTRuntimePolicy struct {
	capability KimiSRTCapability
	stateHome  string
}

// NewKimiSRTRuntimePolicy constructs the Kimi Code 0.29.2 external-sandbox
// policy from a filesystem-derived capability. Other generations fail closed
// during ProbeKimiSRTCapability.
func NewKimiSRTRuntimePolicy(capability KimiSRTCapability, stateHome string) (*KimiSRTRuntimePolicy, error) {
	if err := capability.validate(); err != nil {
		return nil, err
	}
	if _, err := capability.revalidate(""); err != nil {
		return nil, err
	}
	home, err := canonicalKimiSRTStateHome(stateHome)
	if err != nil {
		return nil, err
	}
	return &KimiSRTRuntimePolicy{capability: capability, stateHome: home}, nil
}

func kimiRuntimeExecutableIdentity(policy *KimiSRTRuntimePolicy) *RuntimeExecutableIdentity {
	if policy == nil {
		return nil
	}
	return policy.capability.runtimeExecutableIdentity()
}

func probeKimiSRTCapability(executablePath string, expectedDigest [sha256.Size]byte, expectedSize int64) (KimiSRTCapability, error) {
	if strings.TrimSpace(executablePath) == "" {
		executablePath = "kimi"
	}
	resolved, err := exec.LookPath(executablePath)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code executable not found at %q: %w", executablePath, err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("canonicalize Kimi Code executable: %w", err)
	}
	canonicalExecutable, err := filepath.EvalSymlinks(filepath.Clean(resolved))
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("resolve Kimi Code executable: %w", err)
	}
	canonicalExecutable, err = filepath.Abs(canonicalExecutable)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("canonicalize Kimi Code executable target: %w", err)
	}
	executableInfo, err := os.Stat(canonicalExecutable)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("stat Kimi Code executable: %w", err)
	}
	if !executableInfo.Mode().IsRegular() || executableInfo.Mode().Perm()&0o111 == 0 {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code executable must be an executable regular file")
	}
	if executableInfo.Size() != expectedSize {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code executable size does not match pinned %s@%s",
			kimiSRTPackageName, kimiSRTSupportedVersion)
	}

	packageRoot := filepath.Dir(filepath.Dir(canonicalExecutable))
	wantExecutable := filepath.Join(packageRoot, filepath.FromSlash(kimiSRTExecutableRelativePath))
	wantExecutable, err = filepath.EvalSymlinks(wantExecutable)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("resolve Kimi Code package bin target: %w", err)
	}
	wantExecutable, err = filepath.Abs(wantExecutable)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("canonicalize Kimi Code package bin target: %w", err)
	}
	if wantExecutable != canonicalExecutable {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code executable is not the pinned %s package entrypoint", kimiSRTExecutableRelativePath)
	}

	manifestPath := filepath.Join(packageRoot, "package.json")
	manifestInfo, err := os.Lstat(manifestPath)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("inspect Kimi Code package manifest: %w", err)
	}
	if manifestInfo.Mode()&os.ModeSymlink != 0 || !manifestInfo.Mode().IsRegular() {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code package manifest must be a non-symlink regular file")
	}
	if manifestInfo.Size() > kimiSRTManifestMaxBytes {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code package manifest exceeds %d bytes", kimiSRTManifestMaxBytes)
	}
	manifestRaw, err := os.ReadFile(manifestPath)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("read Kimi Code package manifest: %w", err)
	}
	manifestAfter, err := os.Lstat(manifestPath)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("restat Kimi Code package manifest: %w", err)
	}
	if !os.SameFile(manifestInfo, manifestAfter) {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code package manifest changed during capability probe")
	}
	var manifest struct {
		Name    string            `json:"name"`
		Version string            `json:"version"`
		Bin     map[string]string `json:"bin"`
	}
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return KimiSRTCapability{}, fmt.Errorf("decode Kimi Code package manifest: %w", err)
	}
	if manifest.Name != kimiSRTPackageName || manifest.Version != kimiSRTSupportedVersion {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code SRT requires exact package %s@%s, got %s@%s",
			kimiSRTPackageName, kimiSRTSupportedVersion, manifest.Name, manifest.Version)
	}
	if len(manifest.Bin) != 1 || manifest.Bin["kimi"] != kimiSRTExecutableRelativePath {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code package bin contract changed")
	}

	executableDigest, err := kimiSHA256File(canonicalExecutable)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("hash Kimi Code executable: %w", err)
	}
	executableAfter, err := os.Stat(canonicalExecutable)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("restat Kimi Code executable: %w", err)
	}
	if !os.SameFile(executableInfo, executableAfter) {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code executable changed during capability probe")
	}
	if executableDigest != expectedDigest {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code executable content does not match pinned %s@%s",
			kimiSRTPackageName, kimiSRTSupportedVersion)
	}
	return KimiSRTCapability{
		executablePath:        canonicalExecutable,
		executableDigest:      executableDigest,
		executableSize:        executableInfo.Size(),
		packageManifestPath:   manifestPath,
		packageManifestDigest: sha256.Sum256(manifestRaw),
		valid:                 true,
	}, nil
}

func (c KimiSRTCapability) validate() error {
	if !c.valid || strings.TrimSpace(c.executablePath) == "" || strings.TrimSpace(c.packageManifestPath) == "" || c.executableSize <= 0 ||
		c.executableDigest == ([sha256.Size]byte{}) || c.packageManifestDigest == ([sha256.Size]byte{}) {
		return fmt.Errorf("Kimi Code SRT capability was not constructed by ProbeKimiSRTCapability")
	}
	return nil
}

// revalidate checks both the immutable snapshot and an optional configured
// executable alias, then returns the canonical path that must be launched.
func (c KimiSRTCapability) revalidate(configuredExecutable string) (string, error) {
	if err := c.validate(); err != nil {
		return "", err
	}
	current, err := probeKimiSRTCapability(c.executablePath, c.executableDigest, c.executableSize)
	if err != nil {
		return "", fmt.Errorf("revalidate Kimi Code SRT executable: %w", err)
	}
	if current.packageManifestPath != c.packageManifestPath || current.packageManifestDigest != c.packageManifestDigest {
		return "", fmt.Errorf("Kimi Code package manifest changed after capability probe")
	}
	if strings.TrimSpace(configuredExecutable) != "" {
		configured, err := probeKimiSRTCapability(configuredExecutable, c.executableDigest, c.executableSize)
		if err != nil {
			return "", fmt.Errorf("validate configured Kimi Code executable: %w", err)
		}
		if configured.executablePath != c.executablePath || configured.packageManifestPath != c.packageManifestPath {
			return "", fmt.Errorf("configured Kimi Code executable does not match the probed capability")
		}
	}
	return c.executablePath, nil
}

func decodeKimiSRTDigest(raw string) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	decoded, err := hex.DecodeString(raw)
	if err != nil || len(decoded) != len(digest) {
		return digest, fmt.Errorf("invalid SHA-256 digest")
	}
	copy(digest[:], decoded)
	return digest, nil
}

func kimiSHA256File(path string) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := os.Open(path)
	if err != nil {
		return digest, err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return digest, err
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

func canonicalKimiSRTStateHome(path string) (string, error) {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("Kimi Code SRT state home must be an absolute existing directory")
	}
	clean := filepath.Clean(path)
	if filepath.Dir(clean) == clean {
		return "", fmt.Errorf("Kimi Code SRT state home must not be a filesystem root")
	}
	leaf, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("inspect Kimi Code SRT state home: %w", err)
	}
	if leaf.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("Kimi Code SRT state home must not be a symlink")
	}
	canonical, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", fmt.Errorf("resolve Kimi Code SRT state home: %w", err)
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return "", fmt.Errorf("canonicalize Kimi Code SRT state home: %w", err)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", fmt.Errorf("stat Kimi Code SRT state home: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("Kimi Code SRT state home is not a directory")
	}
	if canonical != clean {
		return "", fmt.Errorf("Kimi Code SRT state home must already be canonical")
	}
	return canonical, nil
}

func validateKimiSRTConfig(cfg Config) error {
	policy := cfg.KimiSRTRuntimePolicy
	if policy == nil {
		if cfg.RuntimeProcessLauncher.isExternalSandbox() {
			return fmt.Errorf("legacy Kimi Code cannot use an external sandbox runtime process launcher")
		}
		return nil
	}
	if err := policy.capability.validate(); err != nil || strings.TrimSpace(policy.stateHome) == "" {
		return fmt.Errorf("Kimi Code SRT runtime policy was not constructed by NewKimiSRTRuntimePolicy")
	}
	if cfg.CLIVersion != "" && cfg.CLIVersion != kimiSRTSupportedVersion {
		return fmt.Errorf("Kimi Code SRT configured version = %q, want exact %s", cfg.CLIVersion, kimiSRTSupportedVersion)
	}
	if !cfg.RuntimeProcessLauncher.selected || cfg.RuntimeProcessLauncher.launcher == nil {
		return fmt.Errorf("Kimi Code SRT requires an explicitly selected runtime process launcher")
	}
	if !cfg.RuntimeProcessLauncher.isExternalSandbox() {
		return fmt.Errorf("Kimi Code SRT requires an external sandbox runtime process launcher")
	}
	if !cfg.RuntimeProcessLauncher.enforcesRuntimeExecutableIdentity() {
		return fmt.Errorf("Kimi Code SRT requires final-spawn executable identity enforcement")
	}
	if _, err := policy.capability.revalidate(cfg.ExecutablePath); err != nil {
		return err
	}

	stateHome := ""
	stateOwners := 0
	for key, value := range cfg.Env {
		if strings.EqualFold(strings.TrimSpace(key), kimiSRTStateEnv) {
			stateOwners++
			stateHome = value
		}
	}
	if stateOwners != 1 || stateHome != policy.stateHome {
		return fmt.Errorf("Kimi Code SRT requires exactly one daemon-owned KIMI_CODE_HOME")
	}
	return nil
}

func (p *KimiSRTRuntimePolicy) verifyInitialize(result json.RawMessage, requireResume bool) error {
	if p == nil {
		return nil
	}
	var response struct {
		ProtocolVersion   int `json:"protocolVersion"`
		AgentCapabilities *struct {
			LoadSession         *bool                      `json:"loadSession"`
			SessionCapabilities map[string]json.RawMessage `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
		AgentInfo *struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"agentInfo"`
	}
	if err := json.Unmarshal(result, &response); err != nil {
		return fmt.Errorf("decode Kimi Code SRT initialize capability: %w", err)
	}
	if response.ProtocolVersion != 1 {
		return fmt.Errorf("Kimi Code SRT initialize protocolVersion = %d, want 1", response.ProtocolVersion)
	}
	if response.AgentInfo == nil || response.AgentInfo.Name != kimiSRTAgentName {
		name := ""
		if response.AgentInfo != nil {
			name = response.AgentInfo.Name
		}
		return fmt.Errorf("Kimi Code SRT initialize agentInfo.name = %q, want %q", name, kimiSRTAgentName)
	}
	if response.AgentInfo.Version != kimiSRTSupportedVersion {
		return fmt.Errorf("Kimi Code SRT initialize agentInfo.version = %q, want exact %s",
			response.AgentInfo.Version, kimiSRTSupportedVersion)
	}
	if response.AgentCapabilities == nil || response.AgentCapabilities.LoadSession == nil || !*response.AgentCapabilities.LoadSession {
		return fmt.Errorf("Kimi Code SRT initialize requires agentCapabilities.loadSession = true")
	}
	if requireResume {
		resume, ok := response.AgentCapabilities.SessionCapabilities["resume"]
		if !ok || !isJSONObject(resume) {
			return fmt.Errorf("Kimi Code SRT resume requires agentCapabilities.sessionCapabilities.resume")
		}
	}
	return nil
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false
	}
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}

// selectKimi029PermissionOption accepts only the exact canonical option set
// emitted by @moonshot-ai/kimi-code 0.29. A recognized single-action reject is
// still selected for an unexpected request shape so the agent can end the
// action cleanly; otherwise the caller returns a JSON-RPC error.
func selectKimi029PermissionOption(params json.RawMessage) (optionID string, grant bool, ok bool) {
	var request struct {
		Options []acpPermissionOption `json:"options"`
	}
	if err := json.Unmarshal(params, &request); err != nil {
		return "", false, false
	}
	want := map[string]string{
		"approve_once":   acpKindAllowOnce,
		"approve_always": acpKindAllowAlways,
		"reject":         acpKindRejectOnce,
	}
	seen := make(map[string]struct{}, len(request.Options))
	exactCanonicalSet := len(request.Options) == len(want)
	for _, option := range request.Options {
		kind, recognized := want[option.OptionID]
		if !recognized || option.Kind != kind {
			exactCanonicalSet = false
			continue
		}
		if _, duplicate := seen[option.OptionID]; duplicate {
			exactCanonicalSet = false
			continue
		}
		seen[option.OptionID] = struct{}{}
	}
	if exactCanonicalSet && len(seen) == len(want) {
		return "approve_once", true, true
	}
	for _, option := range request.Options {
		if option.OptionID == "reject" && option.Kind == acpKindRejectOnce {
			return option.OptionID, false, true
		}
	}
	return "", false, false
}
