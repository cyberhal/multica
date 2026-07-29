package execenv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"time"
)

// PreparationHelperArg selects the private execution-environment helper mode
// in the multica binary. The daemon runs Prepare/Reuse in that subprocess so a
// blocked filesystem syscall can be terminated without leaving an in-process
// goroutine that may resume writing after the task has already been retried.
const PreparationHelperArg = "__multica_execenv_prepare"

const (
	preparationActionPrepare                 = "prepare"
	preparationActionReuse                   = "reuse"
	preparationActionMaterializeCodexProfile = "materialize_codex_permission_profile"
	preparationWaitDelay                     = 2 * time.Second
)

type preparationRequest struct {
	Action                  string                             `json:"action"`
	Prepare                 *PrepareParams                     `json:"prepare,omitempty"`
	Reuse                   *ReuseParams                       `json:"reuse,omitempty"`
	MaterializeCodexProfile *CodexPermissionProfileConfigInput `json:"materialize_codex_profile,omitempty"`
}

// preparationOpenclawGatewayPin is the private helper-protocol view of an
// OpenclawGatewayPin. Defining a new type intentionally drops MarshalJSON,
// whose public/logging contract masks Token. The helper needs the real token
// over its stdin pipe so it can materialize a working per-task wrapper.
type preparationOpenclawGatewayPin OpenclawGatewayPin

type preparationPrepareParams struct {
	*PrepareParams
	OpenclawGateway preparationOpenclawGatewayPin `json:"OpenclawGateway"`
}

type preparationReuseParams struct {
	*ReuseParams
	OpenclawGateway preparationOpenclawGatewayPin `json:"OpenclawGateway"`
}

type preparationRequestPayload struct {
	Action                  string                             `json:"action"`
	Prepare                 *preparationPrepareParams          `json:"prepare,omitempty"`
	Reuse                   *preparationReuseParams            `json:"reuse,omitempty"`
	MaterializeCodexProfile *CodexPermissionProfileConfigInput `json:"materialize_codex_profile,omitempty"`
}

type preparationResponse struct {
	Environment            *Environment                        `json:"environment,omitempty"`
	CodexPermissionProfile *CodexPermissionProfileConfigResult `json:"codex_permission_profile,omitempty"`
	Error                  string                              `json:"error,omitempty"`
}

// PrepareIsolated executes Prepare in a killable helper process. command must
// name the current multica binary followed by PreparationHelperArg in
// production; accepting a slice also lets tests use the Go test binary as the
// helper without installing a CLI binary.
func PrepareIsolated(ctx context.Context, command []string, params PrepareParams, logger *slog.Logger) (*Environment, error) {
	return runPreparationProcess(ctx, command, preparationRequest{
		Action:  preparationActionPrepare,
		Prepare: &params,
	}, logger)
}

// ReuseIsolated executes Reuse in the same killable helper process contract as
// PrepareIsolated.
func ReuseIsolated(ctx context.Context, command []string, params ReuseParams, logger *slog.Logger) (*Environment, error) {
	return runPreparationProcess(ctx, command, preparationRequest{
		Action: preparationActionReuse,
		Reuse:  &params,
	}, logger)
}

// MaterializeCodexPermissionProfileConfigIsolated executes the final security
// config transaction in the same killable helper boundary as Prepare/Reuse.
func MaterializeCodexPermissionProfileConfigIsolated(ctx context.Context, command []string, input CodexPermissionProfileConfigInput) (CodexPermissionProfileConfigResult, error) {
	response, err := runPreparationProcessResponse(ctx, command, preparationRequest{
		Action:                  preparationActionMaterializeCodexProfile,
		MaterializeCodexProfile: &input,
	}, nil)
	if err != nil {
		return CodexPermissionProfileConfigResult{}, err
	}
	if response.CodexPermissionProfile == nil {
		return CodexPermissionProfileConfigResult{}, errors.New("execenv: preparation helper returned no Codex permission profile")
	}
	return *response.CodexPermissionProfile, nil
}

func runPreparationProcess(ctx context.Context, command []string, request preparationRequest, logger *slog.Logger) (*Environment, error) {
	response, err := runPreparationProcessResponse(ctx, command, request, logger)
	if err != nil {
		return nil, err
	}
	return response.Environment, nil
}

func runPreparationProcessResponse(ctx context.Context, command []string, request preparationRequest, logger *slog.Logger) (preparationResponse, error) {
	if len(command) == 0 || strings.TrimSpace(command[0]) == "" {
		return preparationResponse{}, errors.New("execenv: preparation helper command is empty")
	}
	if ctx.Err() != nil {
		return preparationResponse{}, context.Cause(ctx)
	}
	payload, err := marshalPreparationRequest(request)
	if err != nil {
		return preparationResponse{}, fmt.Errorf("execenv: encode preparation request: %w", err)
	}

	cmd := exec.Command(command[0], command[1:]...)
	controller, err := newPreparationProcessController(cmd)
	if err != nil {
		return preparationResponse{}, fmt.Errorf("execenv: create preparation process controller: %w", err)
	}
	defer controller.close()
	cmd.WaitDelay = preparationWaitDelay
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return preparationResponse{}, fmt.Errorf("execenv: create preparation stdin: %w", err)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		stdin.Close()
		return preparationResponse{}, fmt.Errorf("execenv: start preparation helper: %w", err)
	}
	// The helper blocks decoding stdin. Attach it to the platform's process-tree
	// boundary before releasing the finite request payload, so it cannot spawn a
	// descendant in the gap between Start and ownership setup.
	if err := controller.attach(cmd); err != nil {
		stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = controller.finish()
		return preparationResponse{}, fmt.Errorf("execenv: attach preparation helper process: %w", err)
	}

	writeDone := make(chan error, 1)
	go func() {
		_, writeErr := stdin.Write(payload)
		closeErr := stdin.Close()
		writeDone <- errors.Join(writeErr, closeErr)
	}()
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	var stopErr error
	select {
	case err = <-waitDone:
	case <-ctx.Done():
		stopErr = controller.stop(cmd)
		err = <-waitDone
	}
	writeErr := <-writeDone
	finishErr := controller.finish()
	if lifecycleErr := errors.Join(stopErr, finishErr); lifecycleErr != nil {
		return preparationResponse{}, fmt.Errorf("execenv: stop preparation process tree: %w", lifecycleErr)
	}
	// The context cause is the daemon's stable failure contract. Prefer it over
	// the platform-specific process exit text ("signal: killed", exit 1, ...).
	if ctx.Err() != nil {
		return preparationResponse{}, context.Cause(ctx)
	}
	if err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return preparationResponse{}, fmt.Errorf("execenv: preparation helper failed: %w: %s", err, detail)
		}
		return preparationResponse{}, fmt.Errorf("execenv: preparation helper failed: %w", err)
	}
	if writeErr != nil {
		return preparationResponse{}, fmt.Errorf("execenv: write preparation request: %w", writeErr)
	}

	var response preparationResponse
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		return preparationResponse{}, fmt.Errorf("execenv: decode preparation response: %w", err)
	}
	if response.Error != "" {
		return preparationResponse{}, errors.New(response.Error)
	}
	if response.Environment != nil {
		// logger is intentionally omitted from JSON. Reattach the owning daemon's
		// logger so later cleanup retains its normal diagnostics.
		response.Environment.logger = logger
	}
	return response, nil
}

// marshalPreparationRequest builds the private parent-to-helper payload. A
// methodless view is required for OpenclawGateway so its bearer token survives
// this trusted local process boundary; ordinary json.Marshal calls on the
// public type remain redacted.
func marshalPreparationRequest(request preparationRequest) ([]byte, error) {
	payload := preparationRequestPayload{Action: request.Action, MaterializeCodexProfile: request.MaterializeCodexProfile}
	if request.Prepare != nil {
		payload.Prepare = &preparationPrepareParams{
			PrepareParams:   request.Prepare,
			OpenclawGateway: preparationOpenclawGatewayPin(request.Prepare.OpenclawGateway),
		}
	}
	if request.Reuse != nil {
		payload.Reuse = &preparationReuseParams{
			ReuseParams:     request.Reuse,
			OpenclawGateway: preparationOpenclawGatewayPin(request.Reuse.OpenclawGateway),
		}
	}
	return json.Marshal(payload)
}

func decodePreparationRequest(in io.Reader) (preparationRequest, error) {
	var request preparationRequest
	decoder := json.NewDecoder(in)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return preparationRequest{}, err
	}
	return request, nil
}

// RunPreparationHelper serves the private helper protocol on stdin/stdout.
// Operational errors from Prepare are encoded in the response so the parent
// can preserve them; malformed protocol input/output is returned as a process
// error because the parent cannot safely interpret the result.
func RunPreparationHelper(in io.Reader, out io.Writer, logger *slog.Logger) error {
	request, err := decodePreparationRequest(in)
	if err != nil {
		return fmt.Errorf("decode preparation request: %w", err)
	}

	var response preparationResponse
	switch request.Action {
	case preparationActionPrepare:
		if request.Prepare == nil || request.Reuse != nil || request.MaterializeCodexProfile != nil {
			return errors.New("invalid prepare request")
		}
		env, err := Prepare(*request.Prepare, logger)
		response.Environment = env
		if err != nil {
			response.Error = err.Error()
		}
	case preparationActionReuse:
		if request.Reuse == nil || request.Prepare != nil || request.MaterializeCodexProfile != nil {
			return errors.New("invalid reuse request")
		}
		env, err := ReuseWithError(*request.Reuse, logger)
		response.Environment = env
		if err != nil {
			response.Error = err.Error()
		}
	case preparationActionMaterializeCodexProfile:
		if request.MaterializeCodexProfile == nil || request.Prepare != nil || request.Reuse != nil {
			return errors.New("invalid Codex permission-profile materialization request")
		}
		result, err := MaterializeCodexPermissionProfileConfig(*request.MaterializeCodexProfile)
		response.CodexPermissionProfile = &result
		if err != nil {
			response.CodexPermissionProfile = nil
			response.Error = err.Error()
		}
	default:
		return fmt.Errorf("unknown preparation action %q", request.Action)
	}

	if err := json.NewEncoder(out).Encode(response); err != nil {
		return fmt.Errorf("encode preparation response: %w", err)
	}
	return nil
}
