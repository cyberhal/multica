package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

const (
	grokAuthMethodAPIKey      = "xai.api_key"
	grokAuthMethodCachedToken = "cached_token"
)

type acpSessionRequester func(context.Context, string, map[string]any) (json.RawMessage, error)

type acpSessionOperation struct {
	method string
	params map[string]any
}

type acpHeadlessAuthSelector func([]string) (string, error)

type acpHeadlessAuthUnavailableReason uint8

const (
	acpHeadlessAuthNeedsAPIKey acpHeadlessAuthUnavailableReason = iota + 1
	acpHeadlessAuthNeedsAPIKeyOrCachedLogin
)

type acpHeadlessAuthUnavailableError struct {
	reason acpHeadlessAuthUnavailableReason
}

func (err *acpHeadlessAuthUnavailableError) Error() string {
	switch err.reason {
	case acpHeadlessAuthNeedsAPIKey:
		return "Grok headless authentication requires XAI_API_KEY"
	case acpHeadlessAuthNeedsAPIKeyOrCachedLogin:
		return "Grok headless authentication requires XAI_API_KEY or a cached login"
	default:
		return "Grok headless authentication is unavailable"
	}
}

// setupACPSessionWithAuthentication owns the only allowed ACP session retry:
// AuthRequired means no session was created, so one headless authentication
// may be followed by one retry of the identical operation. Every other error
// is terminal and prompt submission remains the caller's later concern.
func setupACPSessionWithAuthentication(
	ctx context.Context,
	request acpSessionRequester,
	operation acpSessionOperation,
	authMethods []string,
	selectHeadlessAuth acpHeadlessAuthSelector,
) (json.RawMessage, error) {
	if request == nil {
		return nil, newACPSessionSetupError("contract", errors.New("requester is missing"))
	}
	if operation.method != "session/new" && operation.method != "session/load" {
		return nil, newACPSessionSetupError("contract", errors.New("operation is not a session setup method"))
	}
	paramsSnapshot, err := json.Marshal(operation.params)
	if err != nil {
		return nil, newACPSessionSetupError("contract", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, newACPSessionSetupError("session", err)
	}
	params, err := restoreACPSessionParams(paramsSnapshot)
	if err != nil {
		return nil, newACPSessionSetupError("contract", err)
	}
	result, err := request(ctx, operation.method, params)
	if err == nil {
		return result, nil
	}
	if !isACPAuthRequired(err) {
		return nil, newACPSessionSetupError("session", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, newACPSessionSetupError("session", err)
	}
	if selectHeadlessAuth == nil {
		return nil, newACPSessionSetupError("headless authentication selection", errors.New("selector is missing"))
	}
	methodID, err := selectHeadlessAuth(authMethods)
	if err != nil {
		return nil, newACPSessionSetupError("headless authentication selection", err)
	}
	methodID = strings.TrimSpace(methodID)
	if methodID == "" {
		return nil, newACPSessionSetupError("headless authentication selection", errors.New("selector returned an empty method"))
	}
	if err := ctx.Err(); err != nil {
		return nil, newACPSessionSetupError("authenticate", err)
	}
	if _, err := request(ctx, "authenticate", map[string]any{
		"methodId": methodID,
		"_meta":    map[string]any{"headless": true},
	}); err != nil {
		return nil, newACPSessionSetupError("authenticate", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, newACPSessionSetupError("session retry", err)
	}
	params, err = restoreACPSessionParams(paramsSnapshot)
	if err != nil {
		return nil, newACPSessionSetupError("contract", err)
	}
	result, err = request(ctx, operation.method, params)
	if err != nil {
		return nil, newACPSessionSetupError("session retry", err)
	}
	return result, nil
}

// setupGrokACPSession binds Grok's initialize response and child-environment
// presence to the shared response-driven ACP session state machine. Runtime
// execution and model discovery both use this adapter.
func setupGrokACPSession(
	ctx context.Context,
	request acpSessionRequester,
	operation acpSessionOperation,
	initializeResult json.RawMessage,
	childEnv []string,
) (json.RawMessage, error) {
	return setupACPSessionWithAuthentication(
		ctx,
		request,
		operation,
		extractACPAuthMethods(initializeResult),
		func(methods []string) (string, error) {
			return grokHeadlessAuthMethod(methods, envHasNonEmpty(childEnv, "XAI_API_KEY"))
		},
	)
}

// restoreACPSessionParams gives each attempt an independent copy of the same
// JSON operation. A requester cannot mutate the first attempt and thereby
// change the one permitted retry.
func restoreACPSessionParams(snapshot []byte) (map[string]any, error) {
	var params map[string]any
	if err := json.Unmarshal(snapshot, &params); err != nil {
		return nil, err
	}
	return params, nil
}

func isACPAuthRequired(err error) bool {
	var rpcErr *acpRPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == -32000
}

type acpSessionSetupError struct {
	stage              string
	contextCause       error
	headlessAuthReason acpHeadlessAuthUnavailableReason
}

func newACPSessionSetupError(stage string, cause error) error {
	var contextCause error
	switch {
	case errors.Is(cause, context.DeadlineExceeded):
		contextCause = context.DeadlineExceeded
	case errors.Is(cause, context.Canceled):
		contextCause = context.Canceled
	}
	var authUnavailable *acpHeadlessAuthUnavailableError
	var headlessAuthReason acpHeadlessAuthUnavailableReason
	if errors.As(cause, &authUnavailable) {
		switch authUnavailable.reason {
		case acpHeadlessAuthNeedsAPIKey, acpHeadlessAuthNeedsAPIKeyOrCachedLogin:
			headlessAuthReason = authUnavailable.reason
		}
	}
	return &acpSessionSetupError{
		stage:              stage,
		contextCause:       contextCause,
		headlessAuthReason: headlessAuthReason,
	}
}

func (err *acpSessionSetupError) Error() string {
	message := "ACP " + err.stage + " failed"
	if err.headlessAuthReason != 0 {
		message += ": " + (&acpHeadlessAuthUnavailableError{reason: err.headlessAuthReason}).Error()
	}
	return message
}

func (err *acpSessionSetupError) Unwrap() error {
	if err.contextCause == nil && err.headlessAuthReason != 0 {
		return &acpHeadlessAuthUnavailableError{reason: err.headlessAuthReason}
	}
	return err.contextCause
}

// grokHeadlessAuthMethod selects only Grok methods that can complete without an
// interactive console or browser. It is consulted only after AuthRequired;
// advertised methods never trigger authentication on their own.
func grokHeadlessAuthMethod(methods []string, haveAPIKey bool) (string, error) {
	offered := make(map[string]struct{}, len(methods))
	for _, method := range methods {
		method = strings.TrimSpace(method)
		if method != "" {
			offered[method] = struct{}{}
		}
	}
	if _, ok := offered[grokAuthMethodAPIKey]; ok && haveAPIKey {
		return grokAuthMethodAPIKey, nil
	}
	if _, ok := offered[grokAuthMethodCachedToken]; ok {
		return grokAuthMethodCachedToken, nil
	}
	if _, ok := offered[grokAuthMethodAPIKey]; ok {
		return "", &acpHeadlessAuthUnavailableError{reason: acpHeadlessAuthNeedsAPIKey}
	}
	return "", &acpHeadlessAuthUnavailableError{reason: acpHeadlessAuthNeedsAPIKeyOrCachedLogin}
}
