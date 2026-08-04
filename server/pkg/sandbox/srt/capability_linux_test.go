//go:build linux

package srt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBoundaryCapabilityProbeEnvironmentAndFailureAreContentFree(t *testing.T) {
	const (
		secretName  = "MULTICA_SRT_BWRAP_PROBE_CANARY"
		secretValue = "tok_bwrap_probe_canary"
		queryCanary = "query_bwrap_probe_canary"
		pathCanary  = "/arbitrary/private/bwrap-probe-canary.txt"
	)
	t.Setenv(secretName, secretValue)
	binDir := t.TempDir()
	leakMarker := filepath.Join(t.TempDir(), "environment-leaked")
	bwrapPath := filepath.Join(binDir, "bwrap")
	script := "#!/bin/sh\n" +
		"if [ -n \"$" + secretName + "\" ]; then printf leaked > \"" + leakMarker + "\"; fi\n" +
		"printf 'prompt=do-not-disclose token=" + secretValue + " https://example.test/api?secret=" + queryCanary + " " + pathCanary + "\\n' >&2\n" +
		"exit 42\n"
	if err := os.WriteFile(bwrapPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	err := validateBoundaryCapability(Installation{
		DaemonPath: binDir,
		Dependencies: map[string]ExecutableIdentity{
			"bwrap": {Path: bwrapPath},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "probe details suppressed") {
		t.Fatalf("capability error = %v, want stable suppressed failure", err)
	}
	if _, statErr := os.Stat(leakMarker); !os.IsNotExist(statErr) {
		t.Fatalf("capability probe inherited daemon environment; marker stat error = %v", statErr)
	}
	for _, disclosed := range []string{"do-not-disclose", secretValue, queryCanary, pathCanary} {
		if strings.Contains(err.Error(), disclosed) {
			t.Errorf("capability error disclosed %q: %q", disclosed, err)
		}
	}
}
