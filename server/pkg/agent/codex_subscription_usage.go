package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	codexFiveHourWindowMinutes = 5 * 60
	codexWeeklyWindowMinutes   = 7 * 24 * 60
	codexUsageProbeTimeout     = 15 * time.Second
)

// CodexSubscriptionUsage is the account-level quota consumption reported by
// Codex for subscription plans. It is intentionally separate from per-task
// token usage: local Codex sessions outside Multica consume the same windows.
type CodexSubscriptionUsage struct {
	FiveHourPercent *int
	WeeklyPercent   *int
}

type codexRateLimitWindow struct {
	UsedPercent        int  `json:"usedPercent"`
	WindowDurationMins *int `json:"windowDurationMins"`
}

type codexRateLimitsResponse struct {
	RateLimits *struct {
		Primary   *codexRateLimitWindow `json:"primary"`
		Secondary *codexRateLimitWindow `json:"secondary"`
	} `json:"rateLimits"`
}

// ReadCodexSubscriptionUsage asks the authenticated Codex app-server for the
// account's current rate-limit windows. supported is false for API-key and
// other plans that do not expose a recognized subscription window.
func ReadCodexSubscriptionUsage(ctx context.Context, executablePath string) (usage CodexSubscriptionUsage, supported bool, err error) {
	if strings.TrimSpace(executablePath) == "" {
		return CodexSubscriptionUsage{}, false, fmt.Errorf("codex executable path is empty")
	}

	probeCtx, cancel := context.WithTimeout(ctx, codexUsageProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, executablePath, "app-server", "--listen", "stdio://")
	hideAgentWindow(cmd)
	configureProcessGroup(cmd)
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			signalProcessGroup(cmd.Process, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = codexProcessWaitDelay()
	cmd.Stderr = io.Discard

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return CodexSubscriptionUsage{}, false, fmt.Errorf("codex usage stdout pipe: %w", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return CodexSubscriptionUsage{}, false, fmt.Errorf("codex usage stdin pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return CodexSubscriptionUsage{}, false, fmt.Errorf("start codex usage probe: %w", err)
	}

	client := &codexClient{
		cfg:              Config{Logger: slog.Default()},
		stdin:            stdin,
		pending:          make(map[int]*pendingRPC),
		processDone:      make(chan struct{}),
		handshakeTimeout: codexUsageProbeTimeout,
		pid:              cmd.Process.Pid,
	}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line != "" {
				client.handleLine(line)
			}
		}
		if scanErr := scanner.Err(); scanErr != nil {
			client.markProcessExited(fmt.Errorf("%w: %v", errCodexProcessExited, scanErr))
			return
		}
		client.markProcessExited(errCodexProcessExited)
	}()

	defer func() {
		_ = stdin.Close()
		cancel()
		_ = cmd.Wait()
		<-readerDone
	}()

	if _, err := client.request(probeCtx, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "multica-daemon",
			"title":   "Multica Daemon",
			"version": "1",
		},
		"capabilities": map[string]any{
			"experimentalApi": true,
		},
	}); err != nil {
		return CodexSubscriptionUsage{}, false, fmt.Errorf("initialize codex usage probe: %w", err)
	}
	client.notify("initialized")

	raw, err := client.request(probeCtx, "account/rateLimits/read", nil)
	if err != nil {
		return CodexSubscriptionUsage{}, false, fmt.Errorf("read codex rate limits: %w", err)
	}
	return parseCodexSubscriptionUsage(raw)
}

func parseCodexSubscriptionUsage(raw json.RawMessage) (CodexSubscriptionUsage, bool, error) {
	var response codexRateLimitsResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		return CodexSubscriptionUsage{}, false, fmt.Errorf("decode codex rate limits: %w", err)
	}
	if response.RateLimits == nil {
		return CodexSubscriptionUsage{}, false, nil
	}

	var usage CodexSubscriptionUsage
	rateLimitList := []*codexRateLimitWindow{
		response.RateLimits.Primary,
		response.RateLimits.Secondary,
	}
	for _, window := range rateLimitList {
		if window == nil || window.WindowDurationMins == nil {
			continue
		}
		switch *window.WindowDurationMins {
		case codexFiveHourWindowMinutes:
			percent := clampPercent(window.UsedPercent)
			usage.FiveHourPercent = &percent
		case codexWeeklyWindowMinutes:
			percent := clampPercent(window.UsedPercent)
			usage.WeeklyPercent = &percent
		}
	}

	return usage, usage.FiveHourPercent != nil || usage.WeeklyPercent != nil, nil
}

func clampPercent(value int) int {
	switch {
	case value < 0:
		return 0
	case value > 100:
		return 100
	default:
		return value
	}
}
