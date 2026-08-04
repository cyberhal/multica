package agent

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// classifyACPSetupFailure keeps task cancellation semantics stable even when
// the task context ends during initialize/auth/session setup rather than the
// prompt request. fallback is the provider-specific protocol error for every
// non-context failure.
func classifyACPSetupFailure(provider string, timeout time.Duration, runErr, requestErr error, fallback string) (string, string) {
	contextErr := runErr
	if contextErr == nil {
		contextErr = requestErr
	}
	switch {
	case errors.Is(contextErr, context.DeadlineExceeded):
		return "timeout", fmt.Sprintf("%s timed out after %s", provider, timeout)
	case errors.Is(contextErr, context.Canceled):
		return "aborted", "execution cancelled"
	default:
		return "failed", fallback
	}
}
