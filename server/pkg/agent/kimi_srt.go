package agent

import (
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
)

//go:generate go run ./internal/kimicontract/cmd/kimi-contract-gen -fixture ./testdata/kimi-code-0.32.0-contract.json -output ./kimi_srt_contract_generated.go

const kimiSRTStateEnv = "KIMI_CODE_HOME"

const (
	KimiExternalSRTStageCapability = "capability"
	KimiExternalSRTStageState      = "state"
	KimiExternalSRTStagePolicy     = "policy"
	KimiExternalSRTStageSetup      = "setup"

	KimiExternalSRTClassIdentityRejected      = "identity_rejected"
	KimiExternalSRTClassSharedHomeUnavailable = "shared_home_unavailable"
	KimiExternalSRTClassTaskStateUnavailable  = "task_state_unavailable"
	KimiExternalSRTClassPolicyRejected        = "policy_rejected"
)

type kimiExternalSRTBoundaryError struct {
	stage string
	class string
}

func (err *kimiExternalSRTBoundaryError) Error() string {
	return fmt.Sprintf("kimi external SRT failure: stage=%s class=%s; details suppressed", err.stage, err.class)
}

// SanitizeKimiExternalSRTError closes the final daemon/agent diagnostic
// boundary without retaining or unwrapping provider output, paths or manifests.
func SanitizeKimiExternalSRTError(stage, class string, cause error) error {
	if cause == nil {
		return nil
	}
	var boundary *kimiExternalSRTBoundaryError
	if errors.As(cause, &boundary) {
		return boundary
	}
	return &kimiExternalSRTBoundaryError{
		stage: canonicalKimiExternalSRTStage(stage),
		class: canonicalKimiExternalSRTClass(class),
	}
}

func canonicalKimiExternalSRTStage(stage string) string {
	switch stage {
	case KimiExternalSRTStageCapability, KimiExternalSRTStageState, KimiExternalSRTStagePolicy, KimiExternalSRTStageSetup:
		return stage
	default:
		return "unknown"
	}
}

func canonicalKimiExternalSRTClass(class string) string {
	switch class {
	case KimiExternalSRTClassIdentityRejected,
		KimiExternalSRTClassSharedHomeUnavailable,
		KimiExternalSRTClassTaskStateUnavailable,
		KimiExternalSRTClassPolicyRejected,
		"configuration_rejected", "executable_revalidation", "mcp_configuration",
		"process_preparation", "stdout_setup", "stdin_setup", "stderr_setup",
		"process_start", "runtime_readiness", "initialize", "initialize_contract",
		"session_resume", "session_new", "model_selection", "prompt", "process_cleanup",
		"launch_snapshot":
		return class
	default:
		return "unknown"
	}
}

func kimiExternalSRTFailureMessage(stage, class string) string {
	return SanitizeKimiExternalSRTError(stage, class, fmt.Errorf("suppressed")).Error()
}

type kimiSRTDistribution uint8

const (
	kimiSRTDistributionInvalid kimiSRTDistribution = iota
	kimiSRTDistributionNative
	kimiSRTDistributionNPM
)

type kimiSRTArtifactContract struct {
	distribution   kimiSRTDistribution
	platform       string
	executableSize int64
	executableHash [sha256.Size]byte
	manifestSize   int64
	manifestHash   [sha256.Size]byte
}

// KimiSRTCapability is an opaque filesystem-derived identity for one exact
// generated Kimi contract variant. No caller-supplied version or hash can
// construct it outside this package.
type KimiSRTCapability struct {
	distribution        kimiSRTDistribution
	platform            string
	executablePath      string
	executableSize      int64
	executableDigest    [sha256.Size]byte
	packageRoot         string
	packageRootInfo     os.FileInfo
	packageManifestPath string
	packageManifestSize int64
	packageManifestHash [sha256.Size]byte
	valid               bool
}

// ExecutablePath returns the canonical executable bound by the probe.
func (c KimiSRTCapability) ExecutablePath() string { return c.executablePath }

// Version returns the exact generated version pinned by this capability.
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

// ProbeKimiSRTCapability proves either the generated native identity for the
// current supported tuple or the generated npm package/entrypoint identity.
// It never executes the provider.
func ProbeKimiSRTCapability(executablePath string) (KimiSRTCapability, error) {
	platform := runtime.GOOS + "/" + runtime.GOARCH
	contracts, err := productionKimiSRTArtifactContracts(platform)
	if err != nil {
		return KimiSRTCapability{}, err
	}
	return probeKimiSRTCapability(executablePath, platform, contracts)
}

func productionKimiSRTArtifactContracts(platform string) ([]kimiSRTArtifactContract, error) {
	native, ok := kimiSRTNativeArtifactContractForPlatform(platform)
	if !ok {
		return nil, fmt.Errorf("Kimi Code SRT does not support platform %s", platform)
	}
	nativeHash, err := decodeKimiSRTDigest(native.executableSHA256)
	if err != nil {
		return nil, fmt.Errorf("decode generated Kimi native executable digest: %w", err)
	}
	npmManifestHash, err := decodeKimiSRTDigest(kimiSRTNPMManifestSHA256)
	if err != nil {
		return nil, fmt.Errorf("decode generated Kimi npm manifest digest: %w", err)
	}
	npmExecutableHash, err := decodeKimiSRTDigest(kimiSRTNPMExecutableSHA256)
	if err != nil {
		return nil, fmt.Errorf("decode generated Kimi npm executable digest: %w", err)
	}
	return []kimiSRTArtifactContract{
		{
			distribution: kimiSRTDistributionNative,
			platform:     platform, executableSize: native.executableSize, executableHash: nativeHash,
		},
		{
			distribution: kimiSRTDistributionNPM,
			platform:     platform, executableSize: kimiSRTNPMExecutableSize, executableHash: npmExecutableHash,
			manifestSize: kimiSRTNPMManifestSize, manifestHash: npmManifestHash,
		},
	}, nil
}

// KimiSRTRuntimePolicy binds a proved artifact to the daemon-prepared state
// root. Launch revalidates both before any model input can be submitted.
type KimiSRTRuntimePolicy struct {
	capability           KimiSRTCapability
	configuredExecutable string
	stateHome            string
}

// NewKimiSRTRuntimePolicy constructs the exact-version external-sandbox policy
// from a filesystem-derived capability.
func NewKimiSRTRuntimePolicy(capability KimiSRTCapability, configuredExecutable, stateHome string) (*KimiSRTRuntimePolicy, error) {
	if err := capability.validate(); err != nil {
		return nil, err
	}
	configuredExecutable = normalizedKimiSRTConfiguredExecutable(configuredExecutable)
	if _, err := capability.revalidate(configuredExecutable); err != nil {
		return nil, err
	}
	home, err := canonicalKimiSRTStateHome(stateHome)
	if err != nil {
		return nil, err
	}
	return &KimiSRTRuntimePolicy{
		capability:           capability,
		configuredExecutable: configuredExecutable,
		stateHome:            home,
	}, nil
}

func normalizedKimiSRTConfiguredExecutable(configured string) string {
	if strings.TrimSpace(configured) == "" {
		return "kimi"
	}
	return configured
}

func kimiRuntimeExecutableIdentity(policy *KimiSRTRuntimePolicy) *RuntimeExecutableIdentity {
	if policy == nil {
		return nil
	}
	return policy.capability.runtimeExecutableIdentity()
}

func probeKimiSRTCapability(executablePath, platform string, contracts []kimiSRTArtifactContract) (KimiSRTCapability, error) {
	if len(contracts) == 0 {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code SRT has no artifact contract for platform %s", platform)
	}
	for _, contract := range contracts {
		if err := validateKimiSRTArtifactContract(contract, platform); err != nil {
			return KimiSRTCapability{}, err
		}
	}

	canonicalExecutable, executableInfo, err := resolveKimiSRTExecutable(executablePath)
	if err != nil {
		return KimiSRTCapability{}, err
	}
	sizeCandidates := make([]kimiSRTArtifactContract, 0, len(contracts))
	for _, contract := range contracts {
		if executableInfo.Size() == contract.executableSize {
			sizeCandidates = append(sizeCandidates, contract)
		}
	}
	if len(sizeCandidates) == 0 {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code executable size does not match an admitted %s artifact", kimiSRTSupportedVersion)
	}
	executableDigest, err := kimiSHA256StableFile(canonicalExecutable, executableInfo, true)
	if err != nil {
		return KimiSRTCapability{}, fmt.Errorf("hash Kimi Code executable: %w", err)
	}
	matches := make([]kimiSRTArtifactContract, 0, 1)
	for _, contract := range sizeCandidates {
		if executableDigest == contract.executableHash {
			matches = append(matches, contract)
		}
	}
	if len(matches) == 0 {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code executable content does not match an admitted %s artifact", kimiSRTSupportedVersion)
	}
	if len(matches) != 1 {
		return KimiSRTCapability{}, fmt.Errorf("Kimi Code executable identity ambiguously matches multiple distributions")
	}

	contract := matches[0]
	capability := KimiSRTCapability{
		distribution: contract.distribution,
		platform:     platform, executablePath: canonicalExecutable,
		executableSize: executableInfo.Size(), executableDigest: executableDigest,
		valid: true,
	}
	if contract.distribution == kimiSRTDistributionNPM {
		packageRoot, packageRootInfo, manifestPath, manifestRaw, manifestDigest, err := verifyKimiSRTNPMPackage(canonicalExecutable, contract)
		if err != nil {
			return KimiSRTCapability{}, err
		}
		if err := verifyKimiSRTNPMManifestShape(manifestRaw); err != nil {
			return KimiSRTCapability{}, err
		}
		capability.packageRoot = packageRoot
		capability.packageRootInfo = packageRootInfo
		capability.packageManifestPath = manifestPath
		capability.packageManifestSize = int64(len(manifestRaw))
		capability.packageManifestHash = manifestDigest
	}
	return capability, nil
}

func validateKimiSRTArtifactContract(contract kimiSRTArtifactContract, platform string) error {
	if contract.platform == "" || contract.platform != platform || contract.executableSize <= 0 || contract.executableHash == ([sha256.Size]byte{}) {
		return fmt.Errorf("Kimi Code SRT artifact contract does not match platform %s", platform)
	}
	switch contract.distribution {
	case kimiSRTDistributionNative:
		if contract.manifestSize != 0 || contract.manifestHash != ([sha256.Size]byte{}) {
			return fmt.Errorf("Kimi Code native artifact contract contains npm identity")
		}
	case kimiSRTDistributionNPM:
		if contract.manifestSize <= 0 || contract.manifestHash == ([sha256.Size]byte{}) {
			return fmt.Errorf("Kimi Code npm artifact contract is incomplete")
		}
	default:
		return fmt.Errorf("Kimi Code SRT artifact contract has an unknown distribution")
	}
	return nil
}

func resolveKimiSRTExecutable(executablePath string) (string, os.FileInfo, error) {
	if strings.TrimSpace(executablePath) == "" {
		executablePath = "kimi"
	}
	resolved, err := exec.LookPath(executablePath)
	if err != nil {
		return "", nil, fmt.Errorf("Kimi Code executable not found at %q: %w", executablePath, err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", nil, fmt.Errorf("canonicalize Kimi Code executable: %w", err)
	}
	canonicalExecutable, err := filepath.EvalSymlinks(filepath.Clean(resolved))
	if err != nil {
		return "", nil, fmt.Errorf("resolve Kimi Code executable: %w", err)
	}
	canonicalExecutable, err = filepath.Abs(canonicalExecutable)
	if err != nil {
		return "", nil, fmt.Errorf("canonicalize Kimi Code executable target: %w", err)
	}
	executableInfo, err := os.Lstat(canonicalExecutable)
	if err != nil {
		return "", nil, fmt.Errorf("stat Kimi Code executable: %w", err)
	}
	if executableInfo.Mode()&os.ModeSymlink != 0 || !executableInfo.Mode().IsRegular() || executableInfo.Mode().Perm()&0o111 == 0 {
		return "", nil, fmt.Errorf("Kimi Code executable must be an executable non-symlink regular file")
	}
	return canonicalExecutable, executableInfo, nil
}

func verifyKimiSRTNPMPackage(executablePath string, contract kimiSRTArtifactContract) (string, os.FileInfo, string, []byte, [sha256.Size]byte, error) {
	packageRoot := executablePath
	for range strings.Split(filepath.ToSlash(kimiSRTNPMExecutableRelativePath), "/") {
		packageRoot = filepath.Dir(packageRoot)
	}
	wantExecutable := filepath.Join(packageRoot, filepath.FromSlash(kimiSRTNPMExecutableRelativePath))
	if filepath.Clean(wantExecutable) != executablePath {
		return "", nil, "", nil, [sha256.Size]byte{}, fmt.Errorf("Kimi Code executable is not the generated npm %s entrypoint", kimiSRTNPMExecutableRelativePath)
	}
	packageRootInfo, err := os.Lstat(packageRoot)
	if err != nil {
		return "", nil, "", nil, [sha256.Size]byte{}, fmt.Errorf("inspect Kimi Code package root: %w", err)
	}
	if packageRootInfo.Mode()&os.ModeSymlink != 0 || !packageRootInfo.IsDir() {
		return "", nil, "", nil, [sha256.Size]byte{}, fmt.Errorf("Kimi Code package root must be a non-symlink directory")
	}
	manifestPath := filepath.Join(packageRoot, filepath.FromSlash(kimiSRTNPMManifestRelativePath))
	manifestInfo, err := os.Lstat(manifestPath)
	if err != nil {
		return "", nil, "", nil, [sha256.Size]byte{}, fmt.Errorf("inspect Kimi Code package manifest: %w", err)
	}
	if manifestInfo.Mode()&os.ModeSymlink != 0 || !manifestInfo.Mode().IsRegular() {
		return "", nil, "", nil, [sha256.Size]byte{}, fmt.Errorf("Kimi Code package manifest must be a non-symlink regular file")
	}
	if manifestInfo.Size() != contract.manifestSize {
		return "", nil, "", nil, [sha256.Size]byte{}, fmt.Errorf("Kimi Code package manifest size changed")
	}
	manifestRaw, err := kimiReadStableFile(manifestPath, manifestInfo)
	if err != nil {
		return "", nil, "", nil, [sha256.Size]byte{}, fmt.Errorf("read Kimi Code package manifest: %w", err)
	}
	manifestDigest := sha256.Sum256(manifestRaw)
	if manifestDigest != contract.manifestHash {
		return "", nil, "", nil, [sha256.Size]byte{}, fmt.Errorf("Kimi Code package manifest changed")
	}
	packageRootAfter, err := os.Lstat(packageRoot)
	if err != nil || packageRootAfter.Mode()&os.ModeSymlink != 0 || !packageRootAfter.IsDir() || !os.SameFile(packageRootInfo, packageRootAfter) {
		return "", nil, "", nil, [sha256.Size]byte{}, fmt.Errorf("Kimi Code package root changed during verification")
	}
	return packageRoot, packageRootInfo, manifestPath, manifestRaw, manifestDigest, nil
}

func verifyKimiSRTNPMManifestShape(manifestRaw []byte) error {
	var manifest struct {
		Name    string            `json:"name"`
		Version string            `json:"version"`
		Bin     map[string]string `json:"bin"`
	}
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return fmt.Errorf("decode Kimi Code package manifest: %w", err)
	}
	if manifest.Name != kimiSRTPackageName || manifest.Version != kimiSRTSupportedVersion {
		return fmt.Errorf("Kimi Code SRT requires exact package %s@%s, got %s@%s",
			kimiSRTPackageName, kimiSRTSupportedVersion, manifest.Name, manifest.Version)
	}
	if len(manifest.Bin) != 1 || manifest.Bin["kimi"] != kimiSRTNPMExecutableRelativePath {
		return fmt.Errorf("Kimi Code package bin contract changed")
	}
	return nil
}

func kimiSHA256StableFile(path string, before os.FileInfo, requireExecutable bool) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := os.Open(path)
	if err != nil {
		return digest, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return digest, err
	}
	if !os.SameFile(before, opened) || opened.Size() != before.Size() {
		return digest, fmt.Errorf("file changed before hashing")
	}
	hash := sha256.New()
	written, err := io.Copy(hash, io.LimitReader(file, before.Size()+1))
	if err != nil {
		return digest, err
	}
	if written != before.Size() {
		return digest, fmt.Errorf("file size changed while hashing")
	}
	after, err := os.Lstat(path)
	if err != nil {
		return digest, err
	}
	if after.Mode()&os.ModeSymlink != 0 || !after.Mode().IsRegular() ||
		(requireExecutable && after.Mode().Perm()&0o111 == 0) || !os.SameFile(opened, after) || after.Size() != before.Size() {
		return digest, fmt.Errorf("file changed while hashing")
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

func kimiReadStableFile(path string, before os.FileInfo) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, opened) || opened.Size() != before.Size() {
		return nil, fmt.Errorf("file changed before reading")
	}
	raw, err := io.ReadAll(io.LimitReader(file, before.Size()+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != before.Size() {
		return nil, fmt.Errorf("file size changed while reading")
	}
	after, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if after.Mode()&os.ModeSymlink != 0 || !after.Mode().IsRegular() || !os.SameFile(opened, after) || after.Size() != before.Size() {
		return nil, fmt.Errorf("file changed while reading")
	}
	return raw, nil
}

func (c KimiSRTCapability) validate() error {
	if !c.valid || c.platform == "" || strings.TrimSpace(c.executablePath) == "" || c.executableSize <= 0 || c.executableDigest == ([sha256.Size]byte{}) {
		return fmt.Errorf("Kimi Code SRT capability was not constructed by ProbeKimiSRTCapability")
	}
	switch c.distribution {
	case kimiSRTDistributionNative:
		if c.packageRoot != "" || c.packageRootInfo != nil || c.packageManifestPath != "" || c.packageManifestSize != 0 || c.packageManifestHash != ([sha256.Size]byte{}) {
			return fmt.Errorf("Kimi Code native SRT capability contains npm identity")
		}
	case kimiSRTDistributionNPM:
		if c.packageRoot == "" || c.packageRootInfo == nil || c.packageManifestPath == "" || c.packageManifestSize <= 0 || c.packageManifestHash == ([sha256.Size]byte{}) {
			return fmt.Errorf("Kimi Code npm SRT capability is incomplete")
		}
	default:
		return fmt.Errorf("Kimi Code SRT capability has an unknown distribution")
	}
	return nil
}

func (c KimiSRTCapability) artifactContract() kimiSRTArtifactContract {
	return kimiSRTArtifactContract{
		distribution: c.distribution, platform: c.platform,
		executableSize: c.executableSize, executableHash: c.executableDigest,
		manifestSize: c.packageManifestSize, manifestHash: c.packageManifestHash,
	}
}

// revalidate repeats the selected variant's proof and requires an optional
// configured alias to resolve to the same canonical artifact.
func (c KimiSRTCapability) revalidate(configuredExecutable string) (string, error) {
	if err := c.validate(); err != nil {
		return "", err
	}
	current, err := probeKimiSRTCapability(c.executablePath, c.platform, []kimiSRTArtifactContract{c.artifactContract()})
	if err != nil {
		return "", fmt.Errorf("revalidate Kimi Code SRT executable: %w", err)
	}
	if !sameKimiSRTCapabilityIdentity(current, c) {
		return "", fmt.Errorf("Kimi Code artifact changed after capability probe")
	}
	if strings.TrimSpace(configuredExecutable) != "" {
		configured, err := probeKimiSRTCapability(configuredExecutable, c.platform, []kimiSRTArtifactContract{c.artifactContract()})
		if err != nil {
			return "", fmt.Errorf("validate configured Kimi Code executable: %w", err)
		}
		if !sameKimiSRTCapabilityIdentity(configured, c) {
			return "", fmt.Errorf("configured Kimi Code executable does not match the probed capability")
		}
	}
	return c.executablePath, nil
}

func sameKimiSRTCapabilityIdentity(left, right KimiSRTCapability) bool {
	if left.distribution != right.distribution || left.platform != right.platform ||
		left.executablePath != right.executablePath || left.executableSize != right.executableSize || left.executableDigest != right.executableDigest ||
		left.packageRoot != right.packageRoot || left.packageManifestPath != right.packageManifestPath ||
		left.packageManifestSize != right.packageManifestSize || left.packageManifestHash != right.packageManifestHash {
		return false
	}
	if (left.packageRootInfo == nil) != (right.packageRootInfo == nil) ||
		(left.packageRootInfo != nil && !os.SameFile(left.packageRootInfo, right.packageRootInfo)) {
		return false
	}
	return true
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
	if err := policy.capability.validate(); err != nil || policy.configuredExecutable == "" || strings.TrimSpace(policy.stateHome) == "" {
		return fmt.Errorf("Kimi Code SRT runtime policy was not constructed by NewKimiSRTRuntimePolicy")
	}
	if normalizedKimiSRTConfiguredExecutable(cfg.ExecutablePath) != policy.configuredExecutable {
		return fmt.Errorf("Kimi Code SRT configured executable alias changed after policy construction")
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
	if _, err := policy.capability.revalidate(policy.configuredExecutable); err != nil {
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

// selectKimiSRTPermissionOption accepts only the exact canonical option set.
// A recognized one-shot reject is still selected for an unexpected request
// shape so the action can end cleanly; otherwise the caller returns an error.
func selectKimiSRTPermissionOption(params json.RawMessage) (optionID string, grant bool, ok bool) {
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
