package execenv

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/pkg/sandbox"
	"github.com/pelletier/go-toml/v2"
)

// CodexSRTStateInput is the complete daemon-owned input for a task's external
// SRT Codex state. Paths is the canonical Slice 04 projection; task, project,
// runtime-profile, and custom environment input cannot choose CODEX_HOME.
type CodexSRTStateInput struct {
	Paths                       sandbox.TaskPaths
	SharedCodexHome             string
	ShellEnvironmentIncludeOnly []string
	McpConfig                   json.RawMessage
	DisabledRuntimeSkills       []RuntimeSkillRefForEnv
	WorkspaceSkills             []SkillContextForEnv
}

// CodexSRTState is the immutable provider projection exported to daemon
// orchestration. CodexHome is the exact issue root when available and the
// exact task state root for executions without issue continuity.
type CodexSRTState struct {
	codexHome string
}

// CodexHome returns the exact daemon-owned state root captured at preparation.
func (s CodexSRTState) CodexHome() string { return s.codexHome }

// Environment returns the provider-specific managed environment layer. The
// daemon applies it after custom_env together with TaskSandboxEnv.
func (s CodexSRTState) Environment() map[string]string {
	return map[string]string{"CODEX_HOME": s.codexHome}
}

var codexSRTStateSeedManifest = stateSeedManifest{entries: []stateSeedEntry{
	{sourceRelative: "auth.json", destinationRelative: "auth.json", kind: stateSeedFile, behavior: stateSeedWritableIfMissing, optional: true},
	{sourceRelative: "config.toml", destinationRelative: "config.toml", kind: stateSeedFile, behavior: stateSeedWritableReplace, optional: true},
	{sourceRelative: "instructions.md", destinationRelative: "instructions.md", kind: stateSeedFile, behavior: stateSeedWritableReplace, optional: true},
	{sourceRelative: codexModelsCacheFile, destinationRelative: codexModelsCacheFile, kind: stateSeedFile, behavior: stateSeedWritableIfMissing, optional: true},
	{sourceRelative: "skills", destinationRelative: "skills", kind: stateSeedDirectory, behavior: stateSeedWritableReplace, optional: true},
}}

// PrepareCodexSRTState seeds bounded shared Codex state into the exact
// issue-local root, publishes a security-sanitized config, and rejects project
// policy owners before the app-server can start. Shared sources are never
// linked into an SRT-writable root.
func PrepareCodexSRTState(input CodexSRTStateInput) (CodexSRTState, error) {
	codexState := input.Paths.TaskStateDir()
	if issueState, ok := input.Paths.IssueStateDir(); ok {
		codexState = issueState
	}
	codexHome, err := canonicalOwnedDirectory("Codex external-SRT CODEX_HOME", codexState)
	if err != nil {
		return CodexSRTState{}, err
	}
	if err := PreflightCodexProjectSecurity(input.Paths.WorkDir()); err != nil {
		return CodexSRTState{}, err
	}

	sharedHome := strings.TrimSpace(input.SharedCodexHome)
	if sharedHome == "" {
		sharedHome = resolveSharedCodexHome()
	}
	if !filepath.IsAbs(sharedHome) {
		return CodexSRTState{}, errors.New("shared Codex home must be absolute")
	}
	sharedHome = filepath.Clean(sharedHome)
	sharedExists := true
	if _, err := os.Lstat(sharedHome); os.IsNotExist(err) {
		sharedExists = false
	} else if err != nil {
		return CodexSRTState{}, fmt.Errorf("stat shared Codex home: %w", err)
	}
	if sharedExists {
		sharedHome, err = canonicalOwnedDirectory("shared Codex home", sharedHome)
		if err != nil {
			return CodexSRTState{}, err
		}
		for _, writable := range input.Paths.WritableRoots() {
			overlap, overlapErr := existingDirectoriesOverlap(sharedHome, writable)
			if overlapErr != nil {
				return CodexSRTState{}, fmt.Errorf("compare shared Codex home to SRT writable root: %w", overlapErr)
			}
			if overlap {
				return CodexSRTState{}, errors.New("shared Codex home must be outside every SRT writable root")
			}
		}
	}
	if err := removeCodexSRTConfig(filepath.Join(codexHome, "config.toml")); err != nil {
		return CodexSRTState{}, err
	}
	if err := removeOwnedDirectory("Codex external-SRT skills", filepath.Join(codexHome, "skills")); err != nil {
		return CodexSRTState{}, err
	}
	if sharedExists {
		if err := seedRuntimeState(sharedHome, codexHome, codexSRTStateSeedManifest); err != nil {
			return CodexSRTState{}, fmt.Errorf("seed Codex external-SRT state: %w", err)
		}
	}

	if err := replaceCodexSRTWorkspaceSkills(codexHome, input.WorkspaceSkills); err != nil {
		return CodexSRTState{}, err
	}
	if err := materializeCodexSRTConfig(codexHome, filepath.Join(codexHome, "config.toml"), input); err != nil {
		return CodexSRTState{}, err
	}
	return CodexSRTState{codexHome: codexHome}, nil
}

func removeCodexSRTConfig(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat prior external-SRT Codex config: %w", err)
	}
	if info.IsDir() {
		return errors.New("external-SRT Codex config path is a directory")
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove prior external-SRT Codex config: %w", err)
	}
	return nil
}

func replaceCodexSRTWorkspaceSkills(codexHome string, workspaceSkills []SkillContextForEnv) error {
	if len(workspaceSkills) == 0 {
		return nil
	}
	skillsDir := filepath.Join(codexHome, "skills")
	if err := os.MkdirAll(skillsDir, 0o700); err != nil {
		return fmt.Errorf("create external-SRT Codex skills root: %w", err)
	}
	for _, skill := range workspaceSkills {
		name := sanitizeSkillName(skill.Name)
		if name == "" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(skillsDir, name)); err != nil {
			return fmt.Errorf("replace external-SRT Codex workspace skill %q: %w", name, err)
		}
	}
	if err := writeSkillFiles(skillsDir, workspaceSkills, nil); err != nil {
		return fmt.Errorf("write external-SRT Codex workspace skills: %w", err)
	}
	return nil
}

func materializeCodexSRTConfig(codexHome, seededConfigPath string, input CodexSRTStateInput) error {
	data, err := readOptionalCodexSRTConfig(seededConfigPath)
	if err != nil {
		return fmt.Errorf("read seeded Codex config for external SRT: %w", err)
	}
	cfg, err := decodeCodexConfig(data)
	if err != nil {
		return fmt.Errorf("parse seeded Codex config for external SRT: %w", err)
	}
	sanitizeCodexSecurityNamespace(cfg)
	stripSharedCodexSkillRegistry(cfg)
	stripCodexManagedRuntimeLayer(cfg)
	if err := applyCodexSRTRuntimeSettings(cfg, codexHome, input); err != nil {
		return err
	}
	if err := applyCodexManagedMCP(cfg, input.McpConfig); err != nil {
		return err
	}
	encoded, err := toml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("render external-SRT Codex config: %w", err)
	}
	if err := validateCodexSRTConfig(encoded); err != nil {
		return err
	}
	if err := atomicReplaceCodexConfig(filepath.Join(codexHome, "config.toml"), encoded); err != nil {
		return fmt.Errorf("publish external-SRT Codex config: %w", err)
	}
	return nil
}

func readOptionalCodexSRTConfig(path string) ([]byte, error) {
	data, err := readBoundedCodexConfig(path, true)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return data, err
}

func applyCodexSRTRuntimeSettings(cfg map[string]any, codexHome string, input CodexSRTStateInput) error {
	features := ensureMap(cfg, "features")
	delete(features, "network_proxy")
	return applyCodexManagedStateSettings(cfg, codexHome, input.ShellEnvironmentIncludeOnly, input.DisabledRuntimeSkills, input.WorkspaceSkills)
}

func validateCodexSRTConfig(data []byte) error {
	cfg, err := decodeCodexConfig(data)
	if err != nil {
		return fmt.Errorf("round-trip external-SRT Codex config: %w", err)
	}
	if namespace := firstCodexSecurityNamespace(cfg); namespace != "" {
		return fmt.Errorf("external-SRT Codex config retained security owner %s", namespace)
	}
	if features, ok := cfg["features"].(map[string]any); ok {
		if _, exists := features["network_proxy"]; exists {
			return errors.New("external-SRT Codex config retained native network proxy owner")
		}
	}
	return nil
}
