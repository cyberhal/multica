package agent

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestClassifyACPSetupFailure(t *testing.T) {
	tests := []struct {
		name       string
		runErr     error
		requestErr error
		wantStatus string
		wantError  string
	}{
		{name: "run deadline", runErr: context.DeadlineExceeded, requestErr: errors.New("transport closed"), wantStatus: "timeout", wantError: "grok timed out after 3s"},
		{name: "wrapped request deadline", requestErr: fmt.Errorf("request: %w", context.DeadlineExceeded), wantStatus: "timeout", wantError: "grok timed out after 3s"},
		{name: "run cancellation wins", runErr: context.Canceled, requestErr: context.DeadlineExceeded, wantStatus: "aborted", wantError: "execution cancelled"},
		{name: "protocol failure", requestErr: errors.New("bad response"), wantStatus: "failed", wantError: "grok initialize failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, errorMessage := classifyACPSetupFailure("grok", 3*time.Second, tt.runErr, tt.requestErr, "grok initialize failed")
			if status != tt.wantStatus || errorMessage != tt.wantError {
				t.Fatalf("classifyACPSetupFailure() = (%q, %q), want (%q, %q)", status, errorMessage, tt.wantStatus, tt.wantError)
			}
		})
	}
}
