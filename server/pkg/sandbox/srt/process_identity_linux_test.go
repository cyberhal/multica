//go:build linux

package srt

import "testing"

func TestCurrentProcessIdentityTreatsMissingProcessAsGone(t *testing.T) {
	identity, exists, err := currentProcessIdentity(1 << 30)
	if err != nil {
		t.Fatalf("currentProcessIdentity(missing) error = %v", err)
	}
	if exists || identity.PID != 0 {
		t.Fatalf("currentProcessIdentity(missing) = %#v, exists=%v", identity, exists)
	}
}
