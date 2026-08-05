//go:build agentintegration

package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent/internal/kimicontract"
)

func TestKimi032ArtifactURLUsesSingleEscapedTagSegment(t *testing.T) {
	fixture := kimicontract.Fixture{
		Upstream: kimicontract.Upstream{
			Repository: "https://github.com/MoonshotAI/kimi-code",
			ReleaseTag: "@moonshot-ai/kimi-code@0.32.0",
		},
	}
	want := "https://github.com/MoonshotAI/kimi-code/releases/download/%40moonshot-ai%2Fkimi-code%400.32.0/kimi-code-darwin-arm64.zip"
	if got := kimi032ReleaseAssetURL(fixture, "kimi-code-darwin-arm64.zip"); got != want {
		t.Fatalf("release asset URL = %q, want %q", got, want)
	}
}

func TestKimi032MetadataTokenIsScopedToGitHubAPI(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "token-canary")
	githubRequest, err := http.NewRequest(http.MethodGet, "https://api.github.com/repos/MoonshotAI/kimi-code/releases/364677490", nil)
	if err != nil {
		t.Fatal(err)
	}
	setKimi032MetadataHeaders(githubRequest)
	if got := githubRequest.Header.Get("Authorization"); got != "Bearer token-canary" {
		t.Fatalf("GitHub API authorization = %q", got)
	}

	npmRequest, err := http.NewRequest(http.MethodGet, "https://registry.npmjs.org/%40moonshot-ai%2Fkimi-code/0.32.0", nil)
	if err != nil {
		t.Fatal(err)
	}
	setKimi032MetadataHeaders(npmRequest)
	if got := npmRequest.Header.Get("Authorization"); got != "" {
		t.Fatalf("npm request received GitHub authorization: %q", got)
	}

	for _, endpoint := range []string{
		"http://api.github.com/repos/MoonshotAI/kimi-code",
		"https://redirect.api.github.com/repos/MoonshotAI/kimi-code",
		"https://example.test/repos/MoonshotAI/kimi-code",
	} {
		redirect, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		redirect.Header.Set("Authorization", "Bearer token-canary")
		if err := checkKimi032GitHubMetadataRedirect(redirect, []*http.Request{githubRequest}); err == nil {
			t.Fatalf("metadata redirect to %q retained authorization", endpoint)
		}
	}
}

func TestKimi032ArtifactAndInitializeReproducer(t *testing.T) {
	if os.Getenv("MULTICA_RUN_REAL_AGENT_SMOKE") != "1" {
		t.Skip("set MULTICA_RUN_REAL_AGENT_SMOKE=1 to reproduce the official Kimi 0.32 artifact contract")
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "kimi-code-0.32.0-contract.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := kimicontract.ParseStrict(raw)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 10 * time.Minute}
	verifyKimi032GitHubProvenance(t, client, fixture)
	verifyKimi032NPMProvenance(t, client, fixture)

	tempRoot := t.TempDir()
	verifyKimi032PermissionProvenance(t, client, fixture, tempRoot)
	var currentNative string
	for _, artifact := range fixture.Native {
		assetURL := kimi032ReleaseAssetURL(fixture, artifact.Asset)
		archivePath := downloadKimi032Artifact(t, client, assetURL, tempRoot, artifact.Asset, artifact.ArchiveSize, artifact.ArchiveSHA256, nil)
		extracted := ""
		if artifact.GOOS == runtime.GOOS && artifact.GOARCH == runtime.GOARCH {
			extracted = filepath.Join(tempRoot, "current-platform-kimi")
		}
		if err := kimicontract.VerifyNativeZIP(archivePath, artifact, extracted); err != nil {
			t.Fatalf("verify official Kimi native archive %s: %v", artifact.Asset, err)
		}
		if extracted != "" {
			currentNative = extracted
		}
	}

	npmIntegrity, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(fixture.NPM.Integrity, "sha512-"))
	if err != nil {
		t.Fatal(err)
	}
	npmPath := downloadKimi032Artifact(t, client, fixture.NPM.Tarball, tempRoot, "kimi-code-0.32.0.tgz", fixture.NPM.TarballSize, fixture.NPM.TarballSHA256, npmIntegrity)
	if err := kimicontract.VerifyNPMTarball(npmPath, fixture); err != nil {
		t.Fatalf("verify official Kimi npm tarball: %v", err)
	}
	if currentNative == "" {
		t.Fatalf("fixture has no native artifact for test platform %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	verifyKimi032InitializeWithoutPrompt(t, currentNative, fixture)
}

func kimi032ReleaseAssetURL(fixture kimicontract.Fixture, asset string) string {
	escapedTag := strings.ReplaceAll(url.PathEscape(fixture.Upstream.ReleaseTag), "@", "%40")
	return fixture.Upstream.Repository + "/releases/download/" + escapedTag + "/" + url.PathEscape(asset)
}

func verifyKimi032PermissionProvenance(t *testing.T, client *http.Client, fixture kimicontract.Fixture, directory string) {
	t.Helper()
	endpoint := "https://raw.githubusercontent.com/MoonshotAI/kimi-code/" + fixture.Upstream.SourceCommit + "/" + fixture.Permissions.Source
	sourcePath := downloadKimi032Artifact(t, client, endpoint, directory, "permission-source.ts", fixture.Permissions.SourceSize, fixture.Permissions.SourceSHA256, nil)
	raw, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	compact := strings.Join(strings.Fields(string(raw)), "")
	for _, marker := range []string{
		"APPROVE_ONCE_OPTION_ID='approve_once'",
		"APPROVE_ALWAYS_OPTION_ID='approve_always'",
		"REJECT_OPTION_ID='reject'",
		"{optionId:APPROVE_ONCE_OPTION_ID,name:'Approveonce',kind:'allow_once'}",
		"optionId:APPROVE_ALWAYS_OPTION_ID,name:'Approveforthissession',kind:'allow_always'",
		"{optionId:REJECT_OPTION_ID,name:'Reject',kind:'reject_once'}",
		"PLAN_APPROVE_OPTION_ID='plan_approve'",
		"PLAN_REVISE_OPTION_ID='plan_revise'",
		"PLAN_REJECT_AND_EXIT_OPTION_ID='plan_reject_and_exit'",
	} {
		if !strings.Contains(compact, marker) {
			t.Fatalf("exact-tag Kimi permission source is missing normalized contract marker %q", marker)
		}
	}
}

func verifyKimi032GitHubProvenance(t *testing.T, client *http.Client, fixture kimicontract.Fixture) {
	t.Helper()
	apiRoot := "https://api.github.com/repos/MoonshotAI/kimi-code"
	var release struct {
		TagName     string `json:"tag_name"`
		PublishedAt string `json:"published_at"`
		Assets      []struct {
			Name   string `json:"name"`
			Size   int64  `json:"size"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	getKimi032JSON(t, client, apiRoot+"/releases/"+strconv.FormatInt(fixture.Upstream.ReleaseID, 10), &release)
	if release.TagName != fixture.Upstream.ReleaseTag || release.PublishedAt != fixture.Upstream.PublishedAt {
		t.Fatal("official Kimi release tag/publication does not match the checked-in contract")
	}
	publishedAssets := make(map[string]struct {
		size   int64
		digest string
	}, len(release.Assets))
	for _, asset := range release.Assets {
		publishedAssets[asset.Name] = struct {
			size   int64
			digest string
		}{asset.Size, strings.TrimPrefix(asset.Digest, "sha256:")}
	}
	for _, artifact := range fixture.Native {
		published, ok := publishedAssets[artifact.Asset]
		if !ok || published.size != artifact.ArchiveSize || published.digest != artifact.ArchiveSHA256 {
			t.Fatalf("official Kimi release metadata changed for %s", artifact.Asset)
		}
	}

	var ref struct {
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	getKimi032JSON(t, client, apiRoot+"/git/ref/tags/"+url.PathEscape(fixture.Upstream.ReleaseTag), &ref)
	if ref.Object.Type != "tag" || ref.Object.SHA != fixture.Upstream.TagObject {
		t.Fatal("official Kimi release tag object changed")
	}
	var tag struct {
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	getKimi032JSON(t, client, apiRoot+"/git/tags/"+fixture.Upstream.TagObject, &tag)
	if tag.Object.Type != "commit" || tag.Object.SHA != fixture.Upstream.SourceCommit {
		t.Fatal("official Kimi release tag no longer points to the checked-in source commit")
	}
	var commit struct {
		Commit struct {
			Verification struct {
				Verified bool   `json:"verified"`
				Reason   string `json:"reason"`
			} `json:"verification"`
		} `json:"commit"`
	}
	getKimi032JSON(t, client, apiRoot+"/commits/"+fixture.Upstream.SourceCommit, &commit)
	if !commit.Commit.Verification.Verified || commit.Commit.Verification.Reason != "valid" || !fixture.Upstream.SourceCommitVerified {
		t.Fatal("official Kimi source commit signature is not verified")
	}
}

func verifyKimi032NPMProvenance(t *testing.T, client *http.Client, fixture kimicontract.Fixture) {
	t.Helper()
	var metadata struct {
		Name    string            `json:"name"`
		Version string            `json:"version"`
		Bin     map[string]string `json:"bin"`
		Dist    struct {
			Tarball   string `json:"tarball"`
			Integrity string `json:"integrity"`
		} `json:"dist"`
	}
	getKimi032JSON(t, client, "https://registry.npmjs.org/%40moonshot-ai%2Fkimi-code/"+fixture.Version, &metadata)
	if metadata.Name != fixture.NPM.Package || metadata.Version != fixture.Version || len(metadata.Bin) != 1 || metadata.Bin["kimi"] != fixture.NPM.Entrypoint.Path {
		t.Fatal("official Kimi npm package identity changed")
	}
	if metadata.Dist.Tarball != fixture.NPM.Tarball || metadata.Dist.Integrity != fixture.NPM.Integrity {
		t.Fatal("official Kimi npm publication integrity changed")
	}
}

func getKimi032JSON(t *testing.T, client *http.Client, endpoint string, target any) {
	t.Helper()
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	setKimi032MetadataHeaders(request)
	requestClient := client
	if request.Header.Get("Authorization") != "" {
		scopedClient := *client
		scopedClient.CheckRedirect = checkKimi032GitHubMetadataRedirect
		requestClient = &scopedClient
	}
	response, err := requestClient.Do(request)
	if err != nil {
		t.Fatalf("download official Kimi metadata: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("download official Kimi metadata: HTTP %d", response.StatusCode)
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 2<<20))
	if err := decoder.Decode(target); err != nil {
		t.Fatalf("decode official Kimi metadata: %v", err)
	}
}

func setKimi032MetadataHeaders(request *http.Request) {
	if request.URL.Host == "api.github.com" {
		request.Header.Set("Accept", "application/vnd.github+json")
		if token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
	} else {
		request.Header.Set("Accept", "application/json")
	}
	request.Header.Set("User-Agent", "multica-kimi-contract-reproducer")
}

func checkKimi032GitHubMetadataRedirect(request *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many GitHub metadata redirects")
	}
	if request.URL.Scheme != "https" || request.URL.Host != "api.github.com" {
		return errors.New("GitHub metadata redirect left the authenticated HTTPS origin")
	}
	return nil
}

func downloadKimi032Artifact(t *testing.T, client *http.Client, endpoint, directory, name string, expectedSize int64, expectedSHA256 string, expectedSHA512 []byte) string {
	t.Helper()
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("download official Kimi artifact %s: %v", name, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("download official Kimi artifact %s: HTTP %d", name, response.StatusCode)
	}
	if response.ContentLength >= 0 && response.ContentLength != expectedSize {
		t.Fatalf("official Kimi artifact %s size = %d, want %d", name, response.ContentLength, expectedSize)
	}
	destination := filepath.Join(directory, name)
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	sha256Hash := sha256.New()
	writers := []io.Writer{output, sha256Hash}
	var sha512Hash hash.Hash
	if expectedSHA512 != nil {
		sha512Hash = sha512.New()
		writers = append(writers, sha512Hash)
	}
	written, copyErr := io.Copy(io.MultiWriter(writers...), io.LimitReader(response.Body, expectedSize+1))
	closeErr := output.Close()
	if copyErr != nil || closeErr != nil {
		t.Fatalf("store official Kimi artifact %s", name)
	}
	if written != expectedSize || hex.EncodeToString(sha256Hash.Sum(nil)) != expectedSHA256 {
		t.Fatalf("official Kimi artifact %s bytes do not match published identity", name)
	}
	if expectedSHA512 != nil && !bytes.Equal(sha512Hash.Sum(nil), expectedSHA512) {
		t.Fatalf("official Kimi artifact %s does not match npm registry integrity", name)
	}
	return destination
}

func verifyKimi032InitializeWithoutPrompt(t *testing.T, executable string, fixture kimicontract.Fixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stateHome := t.TempDir()
	command := exec.CommandContext(ctx, executable, fixture.Command...)
	command.Env = []string{"HOME=" + stateHome, "KIMI_CODE_HOME=" + stateHome, "PATH=/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin"}
	command.Stderr = io.Discard
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	request := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": 1,
			"clientInfo":      map[string]string{"name": "multica-contract-probe", "version": "0"},
			"clientCapabilities": map[string]any{
				"fs":       map[string]bool{"readTextFile": true, "writeTextFile": true},
				"terminal": true,
			},
		},
	}
	if err := json.NewEncoder(stdin).Encode(request); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Result struct {
			ProtocolVersion   int `json:"protocolVersion"`
			AgentCapabilities struct {
				LoadSession         bool                       `json:"loadSession"`
				MCPCapabilities     map[string]bool            `json:"mcpCapabilities"`
				SessionCapabilities map[string]json.RawMessage `json:"sessionCapabilities"`
			} `json:"agentCapabilities"`
			AgentInfo struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"agentInfo"`
		} `json:"result"`
	}
	if err := json.NewDecoder(bufio.NewReader(stdout)).Decode(&response); err != nil {
		t.Fatalf("read no-prompt Kimi initialize response: %v", err)
	}
	_ = stdin.Close()
	if response.Result.ProtocolVersion != fixture.Initialize.ProtocolVersion || response.Result.AgentInfo.Name != fixture.Initialize.AgentName || response.Result.AgentInfo.Version != fixture.Initialize.AgentVersion || response.Result.AgentCapabilities.LoadSession != fixture.Initialize.LoadSession {
		t.Fatal("official Kimi initialize identity changed")
	}
	resume := response.Result.AgentCapabilities.SessionCapabilities["resume"]
	if fixture.Initialize.Resume && !isJSONObject(resume) {
		t.Fatal("official Kimi initialize resume capability changed")
	}
	for _, transport := range fixture.Initialize.MCPTransports {
		if !response.Result.AgentCapabilities.MCPCapabilities[transport] {
			t.Fatalf("official Kimi initialize missing MCP transport %s", transport)
		}
	}
	wait := make(chan error, 1)
	go func() { wait <- command.Wait() }()
	select {
	case err := <-wait:
		if err != nil {
			t.Fatalf("no-prompt Kimi initialize process exit: %v", err)
		}
	case <-time.After(3 * time.Second):
		cancel()
		<-wait
	}
}
