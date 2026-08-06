package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
)

const repoCheckoutTokenEnv = "MULTICA_REPO_CHECKOUT_TOKEN"

var (
	errRepoCheckoutUnauthorized = errors.New("repo checkout capability is missing or invalid")
	errRepoCheckoutForbidden    = errors.New("repository is not available to this task")
)

type repoCheckoutScope struct {
	Context             context.Context
	WorkspaceID         string
	TaskID              string
	WorkDir             string
	AgentName           string
	IsolatedGitMetadata bool
	RepoRefs            map[string]string
}

type repoCheckoutCapabilityRegistry struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]*repoCheckoutCapability
}

type repoCheckoutCapability struct {
	scope   *repoCheckoutScope
	active  int
	revoked bool
	idle    chan struct{}
}

func (r *repoCheckoutCapabilityRegistry) register(
	ctx context.Context,
	workspaceID string,
	taskID string,
	workDir string,
	agentName string,
	isolatedGitMetadata bool,
	repos []RepoData,
) (string, func(), error) {
	workspaceID = strings.TrimSpace(workspaceID)
	taskID = strings.TrimSpace(taskID)
	workDir = strings.TrimSpace(workDir)
	if ctx == nil {
		return "", nil, errors.New("repo checkout capability context is nil")
	}
	if workspaceID == "" || taskID == "" || workDir == "" {
		return "", nil, errors.New("repo checkout capability identity is incomplete")
	}
	canonicalWorkDir, err := filepath.Abs(workDir)
	if err != nil {
		return "", nil, fmt.Errorf("resolve repo checkout workdir: %w", err)
	}
	canonicalWorkDir, err = filepath.EvalSymlinks(canonicalWorkDir)
	if err != nil {
		return "", nil, fmt.Errorf("resolve repo checkout workdir symlinks: %w", err)
	}

	repoRefs := make(map[string]string, len(repos))
	for _, repo := range repos {
		url := strings.TrimSpace(repo.URL)
		if url == "" {
			continue
		}
		if _, exists := repoRefs[url]; !exists {
			repoRefs[url] = strings.TrimSpace(repo.Ref)
		}
	}

	rawToken := make([]byte, 32)
	if _, err := rand.Read(rawToken); err != nil {
		return "", nil, fmt.Errorf("generate repo checkout capability: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(rawToken)
	digest := sha256.Sum256([]byte(token))
	scopeCtx, cancel := context.WithCancel(ctx)
	scope := &repoCheckoutScope{
		Context:             scopeCtx,
		WorkspaceID:         workspaceID,
		TaskID:              taskID,
		WorkDir:             canonicalWorkDir,
		AgentName:           agentName,
		IsolatedGitMetadata: isolatedGitMetadata,
		RepoRefs:            repoRefs,
	}

	capability := &repoCheckoutCapability{scope: scope, idle: make(chan struct{})}
	r.mu.Lock()
	if r.entries == nil {
		r.entries = make(map[[sha256.Size]byte]*repoCheckoutCapability)
	}
	r.entries[digest] = capability
	r.mu.Unlock()

	var revokeOnce sync.Once
	revoke := func() {
		revokeOnce.Do(func() {
			r.mu.Lock()
			delete(r.entries, digest)
			capability.revoked = true
			if capability.active == 0 {
				close(capability.idle)
			}
			r.mu.Unlock()
			cancel()
			<-capability.idle
		})
	}
	return token, revoke, nil
}

func (r *repoCheckoutCapabilityRegistry) authorize(token, repoURL string) (*repoCheckoutScope, string, func(), error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, "", nil, errRepoCheckoutUnauthorized
	}
	digest := sha256.Sum256([]byte(token))
	r.mu.Lock()
	capability := r.entries[digest]
	if capability == nil || capability.revoked || capability.scope.Context.Err() != nil {
		r.mu.Unlock()
		return nil, "", nil, errRepoCheckoutUnauthorized
	}
	repoURL = strings.TrimSpace(repoURL)
	defaultRef, ok := capability.scope.RepoRefs[repoURL]
	if !ok {
		r.mu.Unlock()
		return nil, "", nil, errRepoCheckoutForbidden
	}
	capability.active++
	scope := capability.scope
	r.mu.Unlock()

	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			r.mu.Lock()
			capability.active--
			if capability.revoked && capability.active == 0 {
				close(capability.idle)
			}
			r.mu.Unlock()
		})
	}
	return scope, defaultRef, release, nil
}
