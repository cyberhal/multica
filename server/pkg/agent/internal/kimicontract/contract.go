package kimicontract

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"go/format"
	"io"
	"net/url"
	"path"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Fixture is the reviewed Kimi artifact and ACP contract. Production code is
// generated from this value; it must never decode the JSON at runtime.
type Fixture struct {
	SchemaVersion int                `json:"schemaVersion"`
	Upstream      Upstream           `json:"upstream"`
	Version       string             `json:"version"`
	Command       []string           `json:"command"`
	Native        []NativeArtifact   `json:"native"`
	NPM           NPMArtifact        `json:"npm"`
	Initialize    InitializeContract `json:"initialize"`
	Permissions   PermissionContract `json:"permissions"`
	State         StateContract      `json:"state"`
}

type Upstream struct {
	Repository           string `json:"repository"`
	ReleaseID            int64  `json:"releaseId"`
	ReleaseTag           string `json:"releaseTag"`
	TagObject            string `json:"tagObject"`
	SourceCommit         string `json:"sourceCommit"`
	SourceCommitVerified bool   `json:"sourceCommitVerified"`
	PublishedAt          string `json:"publishedAt"`
}

type NativeArtifact struct {
	GOOS             string `json:"goos"`
	GOARCH           string `json:"goarch"`
	Asset            string `json:"asset"`
	ArchiveSize      int64  `json:"archiveSize"`
	ArchiveSHA256    string `json:"archiveSha256"`
	Executable       string `json:"executable"`
	ExecutableSize   int64  `json:"executableSize"`
	ExecutableSHA256 string `json:"executableSha256"`
}

type NPMArtifact struct {
	Package       string        `json:"package"`
	Tarball       string        `json:"tarball"`
	Integrity     string        `json:"integrity"`
	TarballSize   int64         `json:"tarballSize"`
	TarballSHA256 string        `json:"tarballSha256"`
	Manifest      NPMManifest   `json:"manifest"`
	Entrypoint    NPMEntrypoint `json:"entrypoint"`
}

type NPMManifest struct {
	Path    string            `json:"path"`
	Size    int64             `json:"size"`
	SHA256  string            `json:"sha256"`
	Name    string            `json:"name"`
	Version string            `json:"version"`
	Bin     map[string]string `json:"bin"`
}

type NPMEntrypoint struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type InitializeContract struct {
	ProtocolVersion int      `json:"protocolVersion"`
	AgentName       string   `json:"agentName"`
	AgentVersion    string   `json:"agentVersion"`
	LoadSession     bool     `json:"loadSession"`
	Resume          bool     `json:"resume"`
	MCPTransports   []string `json:"mcpTransports"`
}

type PermissionContract struct {
	Source       string             `json:"source"`
	SourceSize   int64              `json:"sourceSize"`
	SourceSHA256 string             `json:"sourceSha256"`
	Canonical    []PermissionOption `json:"canonical"`
	FailClosed   []string           `json:"failClosed"`
}

type PermissionOption struct {
	OptionID string `json:"optionId"`
	Kind     string `json:"kind"`
}

type StateContract struct {
	Environment string   `json:"environment"`
	Seed        []string `json:"seed"`
}

// ParseStrict rejects schema drift before validating the closed 0.32 contract.
func ParseStrict(raw []byte) (Fixture, error) {
	if err := rejectSensitiveFixtureData(raw); err != nil {
		return Fixture{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var fixture Fixture
	if err := decoder.Decode(&fixture); err != nil {
		return Fixture{}, fmt.Errorf("decode Kimi contract fixture: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		return Fixture{}, fmt.Errorf("decode Kimi contract fixture: trailing JSON value")
	}
	if err := rejectSensitiveFixture(fixture); err != nil {
		return Fixture{}, err
	}
	if err := validate(fixture); err != nil {
		return Fixture{}, err
	}
	return fixture, nil
}

func validate(fixture Fixture) error {
	if fixture.SchemaVersion != 1 {
		return fmt.Errorf("Kimi contract schemaVersion = %d, want 1", fixture.SchemaVersion)
	}
	if fixture.Version != "0.32.0" {
		return fmt.Errorf("Kimi contract version = %q, want exact 0.32.0", fixture.Version)
	}
	if fixture.Upstream.Repository != "https://github.com/MoonshotAI/kimi-code" {
		return fmt.Errorf("Kimi contract repository is not the official upstream")
	}
	if fixture.Upstream.ReleaseID != 364677490 {
		return fmt.Errorf("Kimi contract release ID does not match the official 0.32.0 release")
	}
	if fixture.Upstream.ReleaseTag != "@moonshot-ai/kimi-code@"+fixture.Version {
		return fmt.Errorf("Kimi contract release tag does not match version")
	}
	if !isHexDigest(fixture.Upstream.TagObject, 40) || !isHexDigest(fixture.Upstream.SourceCommit, 40) {
		return fmt.Errorf("Kimi contract tag/source identity must be a Git SHA-1")
	}
	if !fixture.Upstream.SourceCommitVerified {
		return fmt.Errorf("Kimi contract source commit must have a verified signature")
	}
	if _, err := time.Parse(time.RFC3339, fixture.Upstream.PublishedAt); err != nil {
		return fmt.Errorf("Kimi contract publication timestamp: %w", err)
	}
	if len(fixture.Command) != 1 || fixture.Command[0] != "acp" {
		return fmt.Errorf("Kimi contract command must be exactly [acp]")
	}
	if err := validateNative(fixture.Native); err != nil {
		return err
	}
	if err := validateNPM(fixture.Version, fixture.NPM); err != nil {
		return err
	}
	if err := validateInitialize(fixture.Version, fixture.Initialize); err != nil {
		return err
	}
	if err := validatePermissions(fixture.Permissions); err != nil {
		return err
	}
	return validateState(fixture.State)
}

func validateNative(artifacts []NativeArtifact) error {
	want := map[string]string{
		"darwin/amd64": "kimi-code-darwin-x64.zip",
		"darwin/arm64": "kimi-code-darwin-arm64.zip",
		"linux/amd64":  "kimi-code-linux-x64.zip",
		"linux/arm64":  "kimi-code-linux-arm64.zip",
	}
	if len(artifacts) != len(want) {
		return fmt.Errorf("Kimi native contract has %d variants, want %d", len(artifacts), len(want))
	}
	identities := make(map[string]struct{}, len(artifacts))
	for _, artifact := range artifacts {
		key := artifact.GOOS + "/" + artifact.GOARCH
		wantAsset, supported := want[key]
		if !supported {
			return fmt.Errorf("Kimi native contract contains unsupported tuple %q", key)
		}
		if wantAsset == "" {
			return fmt.Errorf("Kimi native contract contains duplicate tuple %q", key)
		}
		want[key] = ""
		if artifact.Asset != wantAsset || path.Base(artifact.Asset) != artifact.Asset {
			return fmt.Errorf("Kimi native %s asset name does not match the official release", key)
		}
		if artifact.Executable != "kimi" || artifact.ArchiveSize <= 0 || artifact.ExecutableSize <= 0 {
			return fmt.Errorf("Kimi native %s identity is incomplete", key)
		}
		if !isHexDigest(artifact.ArchiveSHA256, 64) || !isHexDigest(artifact.ExecutableSHA256, 64) {
			return fmt.Errorf("Kimi native %s identity has an invalid SHA-256", key)
		}
		identity := strconv.FormatInt(artifact.ExecutableSize, 10) + ":" + artifact.ExecutableSHA256
		if _, duplicate := identities[identity]; duplicate {
			return fmt.Errorf("Kimi native %s executable identity is not distinct", key)
		}
		identities[identity] = struct{}{}
	}
	return nil
}

func validateNPM(version string, artifact NPMArtifact) error {
	if artifact.Package != "@moonshot-ai/kimi-code" || artifact.Manifest.Name != artifact.Package || artifact.Manifest.Version != version {
		return fmt.Errorf("Kimi npm package identity does not match exact version")
	}
	wantTarball := "https://registry.npmjs.org/@moonshot-ai/kimi-code/-/kimi-code-" + version + ".tgz"
	parsedURL, err := url.Parse(artifact.Tarball)
	if err != nil || artifact.Tarball != wantTarball || parsedURL.User != nil || parsedURL.RawQuery != "" || parsedURL.Fragment != "" {
		return fmt.Errorf("Kimi npm tarball URL does not match the exact package/version publication")
	}
	if artifact.TarballSize <= 0 || !isHexDigest(artifact.TarballSHA256, 64) {
		return fmt.Errorf("Kimi npm tarball identity is incomplete")
	}
	if !strings.HasPrefix(artifact.Integrity, "sha512-") {
		return fmt.Errorf("Kimi npm integrity must use sha512")
	}
	integrity, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(artifact.Integrity, "sha512-"))
	if err != nil || len(integrity) != 64 {
		return fmt.Errorf("Kimi npm integrity is malformed")
	}
	if artifact.Manifest.Path != "package.json" || artifact.Manifest.Size <= 0 || !isHexDigest(artifact.Manifest.SHA256, 64) {
		return fmt.Errorf("Kimi npm manifest identity is incomplete")
	}
	if len(artifact.Manifest.Bin) != 1 || artifact.Manifest.Bin["kimi"] != artifact.Entrypoint.Path {
		return fmt.Errorf("Kimi npm bin contract changed")
	}
	if !safeRelativePath(artifact.Entrypoint.Path) || artifact.Entrypoint.Size <= 0 || !isHexDigest(artifact.Entrypoint.SHA256, 64) {
		return fmt.Errorf("Kimi npm entrypoint identity is incomplete")
	}
	if artifact.Manifest.SHA256 == artifact.Entrypoint.SHA256 {
		return fmt.Errorf("Kimi npm entrypoint identity must be independent of manifest metadata")
	}
	return nil
}

func validateInitialize(version string, contract InitializeContract) error {
	if contract.ProtocolVersion != 1 || contract.AgentName != "Kimi Code CLI" || contract.AgentVersion != version || !contract.LoadSession || !contract.Resume {
		return fmt.Errorf("Kimi initialize contract is incomplete or mismatched")
	}
	if !sameStrings(contract.MCPTransports, []string{"http", "sse"}) {
		return fmt.Errorf("Kimi initialize MCP transports changed")
	}
	return nil
}

func validatePermissions(contract PermissionContract) error {
	if contract.Source != "packages/acp-adapter/src/approval.ts" || contract.SourceSize <= 0 || !isHexDigest(contract.SourceSHA256, 64) {
		return fmt.Errorf("Kimi permission provenance changed")
	}
	want := []PermissionOption{
		{OptionID: "approve_once", Kind: "allow_once"},
		{OptionID: "approve_always", Kind: "allow_always"},
		{OptionID: "reject", Kind: "reject_once"},
	}
	if len(contract.Canonical) != len(want) {
		return fmt.Errorf("Kimi canonical permission set changed")
	}
	for index := range want {
		if contract.Canonical[index] != want[index] {
			return fmt.Errorf("Kimi canonical permission set changed")
		}
	}
	if !sameStrings(contract.FailClosed, []string{"plan_opt_*", "plan_approve", "plan_revise", "plan_reject_and_exit", "unknown"}) {
		return fmt.Errorf("Kimi fail-closed permission set changed")
	}
	return nil
}

func validateState(contract StateContract) error {
	if contract.Environment != "KIMI_CODE_HOME" || !sameStrings(contract.Seed, []string{"config.toml", "credentials/"}) {
		return fmt.Errorf("Kimi state seed contract changed")
	}
	return nil
}

// RenderGo deterministically compiles the artifact oracle into the package's
// runtime identity table. It deliberately emits no provenance URLs or ACP
// transcripts, keeping production admission limited to exact identities.
func RenderGo(fixture Fixture, packageName string) ([]byte, error) {
	if err := validate(fixture); err != nil {
		return nil, err
	}
	if packageName == "" {
		return nil, fmt.Errorf("generated package name is empty")
	}
	native := append([]NativeArtifact(nil), fixture.Native...)
	sort.Slice(native, func(i, j int) bool {
		return native[i].GOOS+"/"+native[i].GOARCH < native[j].GOOS+"/"+native[j].GOARCH
	})
	var output strings.Builder
	output.WriteString("// Code generated from testdata/kimi-code-0.32.0-contract.json; DO NOT EDIT.\n\n")
	output.WriteString("package " + packageName + "\n\n")
	fmt.Fprintf(&output, "const (\n\tkimiSRTSupportedVersion = %q\n", fixture.Version)
	fmt.Fprintf(&output, "\tkimiSRTPackageName = %q\n", fixture.NPM.Package)
	fmt.Fprintf(&output, "\tkimiSRTNPMManifestRelativePath = %q\n", fixture.NPM.Manifest.Path)
	fmt.Fprintf(&output, "\tkimiSRTNPMExecutableRelativePath = %q\n", fixture.NPM.Entrypoint.Path)
	fmt.Fprintf(&output, "\tkimiSRTNPMExecutableSize int64 = %d\n", fixture.NPM.Entrypoint.Size)
	fmt.Fprintf(&output, "\tkimiSRTNPMExecutableSHA256 = %q\n", fixture.NPM.Entrypoint.SHA256)
	fmt.Fprintf(&output, "\tkimiSRTNPMManifestSize int64 = %d\n", fixture.NPM.Manifest.Size)
	fmt.Fprintf(&output, "\tkimiSRTNPMManifestSHA256 = %q\n", fixture.NPM.Manifest.SHA256)
	fmt.Fprintf(&output, "\tkimiSRTAgentName = %q\n", fixture.Initialize.AgentName)
	output.WriteString(")\n\n")
	output.WriteString("type kimiSRTNativeArtifactContract struct {\n\texecutableSize int64\n\texecutableSHA256 string\n}\n\n")
	output.WriteString("func kimiSRTNativeArtifactContractForPlatform(platform string) (kimiSRTNativeArtifactContract, bool) {\n\tswitch platform {\n")
	for _, artifact := range native {
		fmt.Fprintf(&output, "\tcase %q:\n\t\treturn kimiSRTNativeArtifactContract{executableSize: %d, executableSHA256: %q}, true\n", artifact.GOOS+"/"+artifact.GOARCH, artifact.ExecutableSize, artifact.ExecutableSHA256)
	}
	output.WriteString("\tdefault:\n\t\treturn kimiSRTNativeArtifactContract{}, false\n\t}\n}\n")
	formatted, err := format.Source([]byte(output.String()))
	if err != nil {
		return nil, fmt.Errorf("format generated Kimi contract: %w", err)
	}
	return formatted, nil
}

func rejectSensitiveFixture(fixture Fixture) error {
	return walkFixtureStrings(reflect.ValueOf(fixture))
}

func walkFixtureStrings(value reflect.Value) error {
	switch value.Kind() {
	case reflect.Interface, reflect.Pointer:
		if !value.IsNil() {
			return walkFixtureStrings(value.Elem())
		}
	case reflect.String:
		return rejectSensitiveString(value.String())
	case reflect.Struct:
		for index := 0; index < value.NumField(); index++ {
			if err := walkFixtureStrings(value.Field(index)); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		for index := 0; index < value.Len(); index++ {
			if err := walkFixtureStrings(value.Index(index)); err != nil {
				return err
			}
		}
	case reflect.Map:
		iterator := value.MapRange()
		for iterator.Next() {
			if err := walkFixtureStrings(iterator.Key()); err != nil {
				return err
			}
			if err := walkFixtureStrings(iterator.Value()); err != nil {
				return err
			}
		}
	}
	return nil
}

func rejectSensitiveFixtureData(raw []byte) error {
	return rejectSensitiveString(string(raw))
}

func rejectSensitiveString(raw string) error {
	lower := strings.ToLower(raw)
	candidates := []string{lower}
	seen := map[string]struct{}{lower: {}}
	for round := 0; round < 3; round++ {
		end := len(candidates)
		for index := 0; index < end; index++ {
			for _, decode := range []func(string) (string, error){url.PathUnescape, url.QueryUnescape} {
				decoded, err := decode(candidates[index])
				decoded = strings.ToLower(decoded)
				if err != nil {
					continue
				}
				if _, ok := seen[decoded]; !ok {
					seen[decoded] = struct{}{}
					candidates = append(candidates, decoded)
				}
			}
		}
	}
	for _, forbidden := range []string{
		"/users/", "/home/", "/private/", `c:\\`, "sessionid", "base_url", "env_key",
		"api_key", "authorization", "bearer ", "secret_canary", "multica_secret",
	} {
		for _, candidate := range candidates {
			if strings.Contains(candidate, forbidden) {
				return fmt.Errorf("Kimi contract fixture contains forbidden local or secret-bearing data")
			}
		}
	}
	return nil
}

func isHexDigest(raw string, length int) bool {
	if len(raw) != length {
		return false
	}
	for _, character := range raw {
		if !(character >= '0' && character <= '9') && !(character >= 'a' && character <= 'f') {
			return false
		}
	}
	return true
}

func safeRelativePath(raw string) bool {
	return raw != "" && !strings.HasPrefix(raw, "/") && path.Clean(raw) == raw && raw != "." && !strings.HasPrefix(raw, "../")
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range want {
		if got[index] != want[index] {
			return false
		}
	}
	return true
}
