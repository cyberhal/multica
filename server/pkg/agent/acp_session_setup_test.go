package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestACPSessionAuthSuccessfulSessionSkipsAuthentication(t *testing.T) {
	t.Parallel()

	params := map[string]any{"cwd": "/work", "mcpServers": []any{}}
	var calls []acpSessionSetupCall
	request := func(_ context.Context, method string, gotParams map[string]any) (json.RawMessage, error) {
		calls = append(calls, snapshotACPSessionSetupCall(t, method, gotParams))
		return json.RawMessage(`{"sessionId":"session-custom"}`), nil
	}
	selectorCalls := 0
	result, err := setupACPSessionWithAuthentication(
		context.Background(),
		request,
		acpSessionOperation{method: "session/new", params: params},
		[]string{"grok.com"},
		func([]string) (string, error) {
			selectorCalls++
			return "", nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if string(result) != `{"sessionId":"session-custom"}` {
		t.Fatalf("result = %s", result)
	}
	if selectorCalls != 0 {
		t.Fatalf("selector calls = %d, want 0", selectorCalls)
	}
	wantCalls := []acpSessionSetupCall{{method: "session/new", params: params}}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("calls = %#v, want %#v", calls, wantCalls)
	}
}

func TestACPSessionAuthRejectsNonSessionOperation(t *testing.T) {
	t.Parallel()

	requestCalls := 0
	_, err := setupACPSessionWithAuthentication(
		context.Background(),
		func(context.Context, string, map[string]any) (json.RawMessage, error) {
			requestCalls++
			return nil, nil
		},
		acpSessionOperation{method: "session/prompt"},
		nil,
		nil,
	)
	if err == nil || requestCalls != 0 {
		t.Fatalf("error = %v, request calls = %d", err, requestCalls)
	}
}

func TestACPSessionAuthRetriesExactAuthRequiredOnce(t *testing.T) {
	t.Parallel()

	params := map[string]any{"cwd": "/work", "mcpServers": []any{map[string]any{"name": "fixture"}}}
	authRequired := &acpRPCError{Method: "session/new", Code: -32000, Message: "canary-message", Data: "canary-data"}
	responses := []struct {
		result json.RawMessage
		err    error
	}{
		{err: authRequired},
		{result: json.RawMessage(`{}`)},
		{result: json.RawMessage(`{"sessionId":"session-xai"}`)},
	}
	var calls []acpSessionSetupCall
	request := func(_ context.Context, method string, gotParams map[string]any) (json.RawMessage, error) {
		calls = append(calls, snapshotACPSessionSetupCall(t, method, gotParams))
		if len(calls) == 1 {
			gotParams["cwd"] = "/mutated"
			gotParams["mcpServers"].([]any)[0].(map[string]any)["name"] = "mutated"
		}
		response := responses[len(calls)-1]
		return response.result, response.err
	}
	selectorCalls := 0
	result, err := setupACPSessionWithAuthentication(
		context.Background(),
		request,
		acpSessionOperation{method: "session/new", params: params},
		[]string{" cached_token ", "xai.api_key", "xai.api_key"},
		func(methods []string) (string, error) {
			selectorCalls++
			return grokHeadlessAuthMethod(methods, true)
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if string(result) != `{"sessionId":"session-xai"}` {
		t.Fatalf("result = %s", result)
	}
	if selectorCalls != 1 {
		t.Fatalf("selector calls = %d, want 1", selectorCalls)
	}
	if len(calls) != 3 || calls[0].method != "session/new" || calls[1].method != "authenticate" || calls[2].method != "session/new" {
		t.Fatalf("call order = %#v", calls)
	}
	if !reflect.DeepEqual(calls[0].params, calls[2].params) {
		t.Fatalf("retried params changed: first=%#v retry=%#v", calls[0].params, calls[2].params)
	}
	if !reflect.DeepEqual(calls[2].params, params) {
		t.Fatalf("retry did not restore immutable params: retry=%#v want=%#v", calls[2].params, params)
	}
	if !reflect.DeepEqual(calls[1].params, map[string]any{
		"methodId": "xai.api_key",
		"_meta":    map[string]any{"headless": true},
	}) {
		t.Fatalf("authenticate params = %#v", calls[1].params)
	}
}

func TestGrokAuthPlanSelectsOnlyHeadlessMethods(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		methods    []string
		haveKey    bool
		want       string
		wantReason acpHeadlessAuthUnavailableReason
	}{
		{name: "API key wins", methods: []string{"cached_token", " xai.api_key ", "xai.api_key"}, haveKey: true, want: "xai.api_key"},
		{name: "cached token", methods: []string{"cached_token", "xai.api_key"}, want: "cached_token"},
		{name: "API key absent", methods: []string{"xai.api_key"}, wantReason: acpHeadlessAuthNeedsAPIKey},
		{name: "interactive only", methods: []string{"grok.com"}, wantReason: acpHeadlessAuthNeedsAPIKeyOrCachedLogin},
		{name: "empty", wantReason: acpHeadlessAuthNeedsAPIKeyOrCachedLogin},
		{name: "unknown only", methods: []string{"future_auth-canary"}, wantReason: acpHeadlessAuthNeedsAPIKeyOrCachedLogin},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := grokHeadlessAuthMethod(test.methods, test.haveKey)
			if got != test.want || (err != nil) != (test.wantReason != 0) {
				t.Fatalf("grokHeadlessAuthMethod() = (%q, %v), want (%q, reason=%d)", got, err, test.want, test.wantReason)
			}
			if err != nil {
				var unavailable *acpHeadlessAuthUnavailableError
				if !errors.As(err, &unavailable) || unavailable.reason != test.wantReason {
					t.Fatalf("actionable reason = %#v, want %d", unavailable, test.wantReason)
				}
				if strings.Contains(err.Error(), "future_auth-canary") {
					t.Fatalf("selector disclosed advertised method: %v", err)
				}
			}
		})
	}
}

func TestACPSessionAuthTerminalFailuresNeverLoop(t *testing.T) {
	t.Parallel()

	authRequired := func(method string) error {
		return &acpRPCError{Method: method, Code: -32000, Message: "secret-message", Data: "secret-data"}
	}
	tests := []struct {
		name      string
		responses []error
		wantCalls []string
	}{
		{name: "non-auth session error", responses: []error{&acpRPCError{Method: "session/new", Code: -32603, Message: "secret-message", Data: "secret-data"}}, wantCalls: []string{"session/new"}},
		{name: "authenticate error", responses: []error{authRequired("session/new"), errors.New("secret-auth")}, wantCalls: []string{"session/new", "authenticate"}},
		{name: "second auth required", responses: []error{authRequired("session/new"), nil, authRequired("session/new")}, wantCalls: []string{"session/new", "authenticate", "session/new"}},
		{name: "retry other error", responses: []error{authRequired("session/new"), nil, errors.New("secret-retry")}, wantCalls: []string{"session/new", "authenticate", "session/new"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var calls []string
			request := func(_ context.Context, method string, _ map[string]any) (json.RawMessage, error) {
				calls = append(calls, method)
				err := test.responses[len(calls)-1]
				if err != nil {
					return nil, err
				}
				return json.RawMessage(`{}`), nil
			}
			_, err := setupACPSessionWithAuthentication(
				context.Background(), request,
				acpSessionOperation{method: "session/new", params: map[string]any{"cwd": "/work"}},
				[]string{"cached_token"},
				func(methods []string) (string, error) { return grokHeadlessAuthMethod(methods, false) },
			)
			if err == nil {
				t.Fatal("setup unexpectedly succeeded")
			}
			if !reflect.DeepEqual(calls, test.wantCalls) {
				t.Fatalf("calls = %v, want %v", calls, test.wantCalls)
			}
			for _, secret := range []string{"secret-message", "secret-data", "secret-auth", "secret-retry"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("stable classification disclosed %q: %v", secret, err)
				}
			}
			if errors.Unwrap(err) != nil {
				t.Fatalf("non-context failure retained a raw cause: %T", errors.Unwrap(err))
			}
		})
	}
}

func TestACPSessionAuthUnsupportedMethodsStopBeforeAuthenticate(t *testing.T) {
	t.Parallel()

	for _, methods := range [][]string{{"xai.api_key"}, {"grok.com"}, nil, {"future_auth-canary"}} {
		methods := methods
		t.Run(fmt.Sprint(methods), func(t *testing.T) {
			var calls []string
			request := func(_ context.Context, method string, _ map[string]any) (json.RawMessage, error) {
				calls = append(calls, method)
				return nil, &acpRPCError{Method: method, Code: -32000, Message: "canary", Data: "canary-data"}
			}
			_, err := setupACPSessionWithAuthentication(
				context.Background(), request,
				acpSessionOperation{method: "session/new", params: map[string]any{"cwd": "/work"}},
				methods,
				func(methods []string) (string, error) { return grokHeadlessAuthMethod(methods, false) },
			)
			if err == nil || !reflect.DeepEqual(calls, []string{"session/new"}) {
				t.Fatalf("error = %v, calls = %v", err, calls)
			}
			var unavailable *acpHeadlessAuthUnavailableError
			if !errors.As(err, &unavailable) {
				t.Fatalf("error lacks actionable headless auth class: %v", err)
			}
			if unavailable.reason != acpHeadlessAuthNeedsAPIKey && unavailable.reason != acpHeadlessAuthNeedsAPIKeyOrCachedLogin {
				t.Fatalf("unexpected actionable class: %d", unavailable.reason)
			}
			for _, canary := range []string{"canary", "canary-data", "future_auth-canary"} {
				if strings.Contains(err.Error(), canary) {
					t.Fatalf("error disclosed %q: %v", canary, err)
				}
			}
		})
	}
}

func TestACPSessionAuthCancellationStopsAtEachBoundary(t *testing.T) {
	t.Parallel()

	t.Run("before session", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		calls := 0
		_, err := setupACPSessionWithAuthentication(ctx, func(context.Context, string, map[string]any) (json.RawMessage, error) {
			calls++
			return nil, nil
		}, acpSessionOperation{method: "session/new"}, nil, nil)
		if !errors.Is(err, context.Canceled) || calls != 0 {
			t.Fatalf("error = %v, calls = %d", err, calls)
		}
	})

	t.Run("after auth required", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		_, err := setupACPSessionWithAuthentication(ctx, func(context.Context, string, map[string]any) (json.RawMessage, error) {
			calls++
			cancel()
			return nil, &acpRPCError{Method: "session/new", Code: -32000}
		}, acpSessionOperation{method: "session/new"}, []string{"cached_token"}, func([]string) (string, error) {
			t.Fatal("selector called after cancellation")
			return "", nil
		})
		if !errors.Is(err, context.Canceled) || calls != 1 {
			t.Fatalf("error = %v, calls = %d", err, calls)
		}
	})

	t.Run("after selector", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		_, err := setupACPSessionWithAuthentication(ctx, func(context.Context, string, map[string]any) (json.RawMessage, error) {
			calls++
			return nil, &acpRPCError{Method: "session/new", Code: -32000}
		}, acpSessionOperation{method: "session/new"}, []string{"cached_token"}, func([]string) (string, error) {
			cancel()
			return "cached_token", nil
		})
		if !errors.Is(err, context.Canceled) || calls != 1 {
			t.Fatalf("error = %v, calls = %d", err, calls)
		}
	})

	t.Run("after authenticate", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var calls []string
		_, err := setupACPSessionWithAuthentication(ctx, func(_ context.Context, method string, _ map[string]any) (json.RawMessage, error) {
			calls = append(calls, method)
			if method == "session/new" {
				return nil, &acpRPCError{Method: method, Code: -32000}
			}
			cancel()
			return json.RawMessage(`{}`), nil
		}, acpSessionOperation{method: "session/new"}, []string{"cached_token"}, func([]string) (string, error) {
			return "cached_token", nil
		})
		if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(calls, []string{"session/new", "authenticate"}) {
			t.Fatalf("error = %v, calls = %v", err, calls)
		}
	})
}

type acpSessionSetupCall struct {
	method string
	params map[string]any
}

func snapshotACPSessionSetupCall(t *testing.T, method string, params map[string]any) acpSessionSetupCall {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("snapshot request params: %v", err)
	}
	var snapshot map[string]any
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatalf("restore request params snapshot: %v", err)
	}
	return acpSessionSetupCall{method: method, params: snapshot}
}
