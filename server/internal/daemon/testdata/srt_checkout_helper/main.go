package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	repoURLEnv         = "SRT_CHECKOUT_REPO_URL"
	barePathEnv        = "SRT_CHECKOUT_BARE_PATH"
	controlProbeEnv    = "SRT_CHECKOUT_CONTROL_PROBE"
	checkoutProofEnv   = "SRT_CHECKOUT_PATH_PROOF"
	tokenProofEnv      = "SRT_CHECKOUT_TOKEN_PROOF"
	runtimeProofEnv    = "SRT_CHECKOUT_RUNTIME_PROOF"
	threadProofEnv     = "SRT_CHECKOUT_THREAD_PROOF"
	diagnosticProofEnv = "SRT_CHECKOUT_DIAGNOSTIC"
)

func main() {
	provider := filepath.Base(os.Args[0])
	if handleCapabilityProbe(provider) {
		return
	}
	diagnostic := requiredEnv(diagnosticProofEnv)
	write(diagnostic, "runtime entered\n", diagnostic)
	if !strings.HasPrefix(os.Getenv("MULTICA_DAEMON_URL"), "http://127.1:") {
		fail(diagnostic, "daemon route", fmt.Errorf("proxy route missing"), nil)
	}

	checkoutCommand := exec.Command("multica", "repo", "checkout", requiredEnv(repoURLEnv))
	var checkoutStderr bytes.Buffer
	checkoutCommand.Stderr = &checkoutStderr
	checkoutOutput, err := checkoutCommand.Output()
	if err != nil {
		fail(diagnostic, "multica repo checkout", err, checkoutStderr.Bytes())
	}
	checkoutPath := strings.TrimSpace(string(checkoutOutput))
	if info, err := os.Stat(filepath.Join(checkoutPath, ".git")); err != nil || !info.IsDir() {
		fail(diagnostic, "private checkout metadata", err, nil)
	}

	run(diagnostic, "git", "-C", checkoutPath, "status", "--short")
	run(diagnostic, "git", "-C", checkoutPath, "checkout", "-b", "srt-endpoint-proof")
	write(filepath.Join(checkoutPath, "srt-endpoint-proof.txt"), "written through daemon endpoint\n", diagnostic)
	run(diagnostic, "git", "-C", checkoutPath, "add", "srt-endpoint-proof.txt")
	run(diagnostic, "git", "-C", checkoutPath, "-c", "user.name=SRT Test", "-c", "user.email=srt@example.test", "commit", "-m", "SRT endpoint proof")

	if output, err := exec.Command("git", "-C", requiredEnv(barePathEnv), "config", "multica.srt-mutated", "true").CombinedOutput(); err == nil {
		fail(diagnostic, "cache config write unexpectedly succeeded", nil, output)
	}
	if err := os.WriteFile(requiredEnv(controlProbeEnv), []byte("forbidden"), 0o600); err == nil {
		fail(diagnostic, "control-root write unexpectedly succeeded", nil, nil)
	}
	write(requiredEnv(checkoutProofEnv), checkoutPath+"\n", diagnostic)
	write(requiredEnv(tokenProofEnv), os.Getenv("MULTICA_REPO_CHECKOUT_TOKEN")+"\n", diagnostic)
	write(requiredEnv(runtimeProofEnv), "started", diagnostic)

	switch provider {
	case "codex":
		serveCodexProtocol(diagnostic)
	case "claude":
		serveClaudeProtocol(diagnostic)
	case "grok":
		serveGrokProtocol(diagnostic)
	default:
		fail(diagnostic, "provider selection", fmt.Errorf("unsupported helper name %q", provider), nil)
	}
}

func handleCapabilityProbe(provider string) bool {
	switch provider {
	case "claude":
		if containsArg("--help") {
			fmt.Println("Usage: claude [options]")
			fmt.Println("--permission-mode <mode> choices: bypassPermissions")
			fmt.Println("--settings <file-or-json>")
			fmt.Println("--setting-sources <sources>")
			fmt.Println("--mcp-config <configs...>")
			fmt.Println("--strict-mcp-config")
			fmt.Println("--bg, --background")
			return true
		}
		if debugPath := argValue("--debug-file"); debugPath != "" {
			_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
			fmt.Println(`{"type":"control_response","response":{"subtype":"success","request_id":"multica-srt-policy","response":{"mode":"bypassPermissions"}}}`)
			_ = os.WriteFile(debugPath, []byte("MDM settings load completed in 0ms\n"), 0o600)
			return true
		}
	case "grok":
		if containsArg("--version") {
			fmt.Println("grok 0.2.118")
			return true
		}
		if containsArg("stdio") && containsArg("--help") {
			fmt.Println("Usage: grok agent stdio [OPTIONS]")
			return true
		}
	}
	return false
}

func serveCodexProtocol(diagnostic string) {
	encoder := json.NewEncoder(os.Stdout)
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			continue
		}
		switch request.Method {
		case "initialize", "thread/name/set":
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{}})
		case "thread/start":
			write(requiredEnv(threadProofEnv), "proved", diagnostic)
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{
				"thread": map[string]any{"id": "thr-srt"}, "approvalPolicy": "never",
				"approvalsReviewer": "user", "sandbox": map[string]any{"type": "dangerFullAccess"},
			}})
		case "turn/start":
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{"turn": map[string]any{"id": "turn-srt"}}})
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{
				"threadId": "thr-srt", "turn": map[string]any{"id": "turn-srt", "status": "completed"},
			}})
		}
	}
}

func serveClaudeProtocol(diagnostic string) {
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		fail(diagnostic, "read Claude prompt", err, nil)
	}
	write(requiredEnv(threadProofEnv), "proved", diagnostic)
	encoder := json.NewEncoder(os.Stdout)
	_ = encoder.Encode(map[string]any{"type": "system", "subtype": "init", "session_id": "sess-srt"})
	_ = encoder.Encode(map[string]any{
		"type": "result", "subtype": "success", "is_error": false,
		"session_id": "sess-srt", "result": "done",
	})
}

func serveGrokProtocol(diagnostic string) {
	encoder := json.NewEncoder(os.Stdout)
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			continue
		}
		switch request.Method {
		case "initialize":
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{
				"protocolVersion":   1,
				"authMethods":       []map[string]any{{"id": "grok.com"}},
				"agentCapabilities": map[string]any{"loadSession": true},
				"_meta":             map[string]any{"agentVersion": "0.2.118"},
			}})
		case "session/new":
			write(requiredEnv(threadProofEnv), "proved", diagnostic)
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{"sessionId": "sess-srt"}})
		case "session/prompt":
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{"stopReason": "end_turn"}})
			return
		}
	}
}

func containsArg(want string) bool {
	for _, argument := range os.Args[1:] {
		if argument == want {
			return true
		}
	}
	return false
}

func argValue(name string) string {
	for index := 1; index+1 < len(os.Args); index++ {
		if os.Args[index] == name {
			return os.Args[index+1]
		}
	}
	return ""
}

func requiredEnv(name string) string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		fmt.Fprintf(os.Stderr, "%s is required\n", name)
		os.Exit(64)
	}
	return value
}

func fail(diagnostic, stage string, err error, output []byte) {
	message := fmt.Sprintf("%s: %v\n%s", stage, err, output)
	_ = os.WriteFile(diagnostic, []byte(message), 0o600)
	os.Exit(70)
}

func run(diagnostic string, args ...string) []byte {
	command := exec.Command(args[0], args[1:]...)
	output, err := command.CombinedOutput()
	if err != nil {
		fail(diagnostic, strings.Join(args, " "), err, output)
	}
	return output
}

func write(path, value, diagnostic string) {
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		fail(diagnostic, "write "+filepath.Base(path), err, nil)
	}
}
