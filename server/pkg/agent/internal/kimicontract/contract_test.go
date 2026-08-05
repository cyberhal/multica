package kimicontract

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKimi032ContractFixture(t *testing.T) {
	fixture := loadFixture(t)
	if fixture.Version != "0.32.0" {
		t.Fatalf("contract version = %q", fixture.Version)
	}
	if len(fixture.Native) != 4 {
		t.Fatalf("native variants = %d, want 4", len(fixture.Native))
	}
	for _, artifact := range fixture.Native {
		if artifact.ArchiveSHA256 == artifact.ExecutableSHA256 {
			t.Fatalf("%s/%s archive digest was substituted for executable identity", artifact.GOOS, artifact.GOARCH)
		}
		if artifact.ExecutableSHA256 == fixture.NPM.Entrypoint.SHA256 && artifact.ExecutableSize == fixture.NPM.Entrypoint.Size {
			t.Fatalf("%s/%s native and npm executable identities are not distinct", artifact.GOOS, artifact.GOARCH)
		}
	}
	if fixture.NPM.Manifest.SHA256 == fixture.NPM.Entrypoint.SHA256 {
		t.Fatal("npm manifest digest was substituted for entrypoint identity")
	}
}

func TestKimi032ContractRejectsSchemaAndIdentityDrift(t *testing.T) {
	original := loadFixture(t)
	tests := []struct {
		name   string
		mutate func(*Fixture)
		want   string
	}{
		{name: "missing native", mutate: func(f *Fixture) { f.Native = f.Native[:3] }, want: "variants"},
		{name: "duplicate tuple", mutate: func(f *Fixture) { f.Native[3] = f.Native[2] }, want: "duplicate"},
		{name: "unsupported tuple", mutate: func(f *Fixture) { f.Native[3].GOOS = "windows" }, want: "unsupported"},
		{name: "wrong asset name", mutate: func(f *Fixture) { f.Native[0].Asset = "unrelated.zip" }, want: "official release"},
		{name: "malformed archive digest", mutate: func(f *Fixture) { f.Native[0].ArchiveSHA256 = "not-a-digest" }, want: "SHA-256"},
		{name: "wrong version", mutate: func(f *Fixture) { f.Version = "0.29" + ".2" }, want: "exact 0.32.0"},
		{name: "prerelease", mutate: func(f *Fixture) { f.Version = "0.32.0-rc.1" }, want: "exact 0.32.0"},
		{name: "build metadata", mutate: func(f *Fixture) { f.Version = "0.32.0+local" }, want: "exact 0.32.0"},
		{name: "npm manifest metadata only", mutate: func(f *Fixture) { f.NPM.Entrypoint.SHA256 = f.NPM.Manifest.SHA256 }, want: "entrypoint"},
		{name: "npm tarball encoded scope", mutate: func(f *Fixture) {
			f.NPM.Tarball = "https://registry.npmjs.org/%40moonshot-ai/kimi-code/-/kimi-code-0.32.0.tgz"
		}, want: "exact package/version"},
		{name: "npm tarball userinfo", mutate: func(f *Fixture) {
			f.NPM.Tarball = "https://mirror@registry.npmjs.org/@moonshot-ai/kimi-code/-/kimi-code-0.32.0.tgz"
		}, want: "exact package/version"},
		{name: "npm tarball query", mutate: func(f *Fixture) { f.NPM.Tarball += "?redirect=1" }, want: "exact package/version"},
		{name: "npm tarball fragment", mutate: func(f *Fixture) { f.NPM.Tarball += "#copy" }, want: "exact package/version"},
		{name: "unsigned source", mutate: func(f *Fixture) { f.Upstream.SourceCommitVerified = false }, want: "verified signature"},
		{name: "permission source digest", mutate: func(f *Fixture) { f.Permissions.SourceSHA256 = "invalid" }, want: "permission provenance"},
		{name: "secret canary", mutate: func(f *Fixture) { f.Initialize.AgentName = "MULTICA_SECRET_CANARY" }, want: "forbidden"},
		{name: "local path", mutate: func(f *Fixture) { f.Permissions.Source = "/Users/operator/private" }, want: "forbidden"},
		{name: "percent encoded local path", mutate: func(f *Fixture) { f.Permissions.Source = "%2FUsers%2Foperator%2Fprivate" }, want: "forbidden"},
		{name: "percent encoded secret canary", mutate: func(f *Fixture) { f.Initialize.AgentName = "%4dULTICA%5fSECRET%5fCANARY" }, want: "forbidden"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := cloneFixture(t, original)
			test.mutate(&fixture)
			raw, err := json.Marshal(fixture)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseStrict(raw); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ParseStrict() error = %v, want %q", err, test.want)
			}
		})
	}

	raw, err := os.ReadFile(fixturePath())
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte(`"schemaVersion": 1`), []byte(`"schemaVersion": 1, "unexpected": true`), 1)
	if _, err := ParseStrict(raw); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("ParseStrict(extra field) error = %v", err)
	}

	raw, err = os.ReadFile(fixturePath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseStrict(append(raw, []byte("\n{}\n")...)); err == nil || !strings.Contains(err.Error(), "trailing JSON value") {
		t.Fatalf("ParseStrict(trailing value) error = %v", err)
	}

	raw, err = os.ReadFile(fixturePath())
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte(`"agentName": "Kimi Code CLI"`), []byte(`"agentName": "\u004dULTICA\u005fSECRET\u005fCANARY"`), 1)
	if _, err := ParseStrict(raw); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("ParseStrict(unicode-escaped canary) error = %v", err)
	}
}

func TestKimi032ContractGenerationIsDeterministicAndDetectsStaleOutput(t *testing.T) {
	fixture := loadFixture(t)
	first, err := RenderGo(fixture, "agent")
	if err != nil {
		t.Fatal(err)
	}
	second, err := RenderGo(fixture, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("fixture-to-Go generation is not deterministic")
	}
	stale := cloneFixture(t, fixture)
	stale.Native[0].ExecutableSize++
	changed, err := RenderGo(stale, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, changed) {
		t.Fatal("changed artifact identity did not make generated output stale")
	}
	for _, forbidden := range []string{"https://", "publishedAt", "permissions", "KIMI_CODE_HOME"} {
		if bytes.Contains(first, []byte(forbidden)) {
			t.Fatalf("generated runtime table leaked non-admission field %q", forbidden)
		}
	}
}

func TestKimi032ContractInitializePermissionAndStateBoundary(t *testing.T) {
	fixture := loadFixture(t)
	if fixture.Initialize.ProtocolVersion != 1 || fixture.Initialize.AgentName != "Kimi Code CLI" || fixture.Initialize.AgentVersion != fixture.Version || !fixture.Initialize.LoadSession || !fixture.Initialize.Resume {
		t.Fatalf("initialize contract = %#v", fixture.Initialize)
	}
	if got := fixture.Permissions.Canonical[0]; got != (PermissionOption{OptionID: "approve_once", Kind: "allow_once"}) {
		t.Fatalf("first canonical permission = %#v", got)
	}
	if strings.Join(fixture.State.Seed, ",") != "config.toml,credentials/" {
		t.Fatalf("seed contract = %#v", fixture.State.Seed)
	}
}

func loadFixture(t *testing.T) Fixture {
	t.Helper()
	raw, err := os.ReadFile(fixturePath())
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := ParseStrict(raw)
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func cloneFixture(t *testing.T, source Fixture) Fixture {
	t.Helper()
	raw, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	var clone Fixture
	if err := json.Unmarshal(raw, &clone); err != nil {
		t.Fatal(err)
	}
	return clone
}

func fixturePath() string {
	return filepath.Join("..", "..", "testdata", "kimi-code-0.32.0-contract.json")
}
