package repocache

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// CheckoutErrorKind is a stable internal classification for checkout failures.
// Error strings intentionally omit remote diagnostics and cache paths because
// they are safe to return through the local daemon's plain-text API.
type CheckoutErrorKind string

const (
	CheckoutErrorInvalidRef  CheckoutErrorKind = "invalid_ref"
	CheckoutErrorRefNotFound CheckoutErrorKind = "ref_not_found"
	CheckoutErrorRemote      CheckoutErrorKind = "remote_failure"
	CheckoutErrorCanceled    CheckoutErrorKind = "canceled"
	CheckoutErrorInternal    CheckoutErrorKind = "internal"
)

// CheckoutError carries private diagnostic context while presenting a concise,
// non-sensitive message to the task-side CLI.
type CheckoutError struct {
	Kind CheckoutErrorKind
	err  error
}

func (e *CheckoutError) Error() string {
	switch e.Kind {
	case CheckoutErrorInvalidRef:
		return "invalid checkout ref"
	case CheckoutErrorRefNotFound:
		return "requested ref was not found"
	case CheckoutErrorRemote:
		return "could not fetch requested ref"
	case CheckoutErrorCanceled:
		return "repo checkout canceled"
	default:
		return "repo checkout failed"
	}
}

func (e *CheckoutError) Unwrap() error { return e.err }

// CheckoutErrorKindOf returns the classified kind, or CheckoutErrorInternal
// for an unclassified implementation failure.
func CheckoutErrorKindOf(err error) CheckoutErrorKind {
	var checkoutErr *CheckoutError
	if errors.As(err, &checkoutErr) {
		return checkoutErr.Kind
	}
	return CheckoutErrorInternal
}

func newCheckoutError(kind CheckoutErrorKind, err error) error {
	return &CheckoutError{Kind: kind, err: err}
}

func checkoutCanceled(err error) error {
	return newCheckoutError(CheckoutErrorCanceled, err)
}

func checkoutMaterializationError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var checkoutErr *CheckoutError
	if errors.As(err, &checkoutErr) {
		return err
	}
	if ctx != nil && ctx.Err() != nil {
		return checkoutCanceled(ctx.Err())
	}
	return newCheckoutError(CheckoutErrorInternal, err)
}

type requestedRefKind uint8

const (
	requestedRefDefault requestedRefKind = iota
	requestedRefName
	requestedRefBranch
	requestedRefTag
	requestedRefObjectID
	requestedRefPseudo
)

type requestedRef struct {
	kind requestedRefKind
	name string
}

var pseudoRefPattern = regexp.MustCompile(`^refs/(?:pull/[1-9][0-9]*|merge-requests/[1-9][0-9]*)/(?:head|merge)$`)

// ValidateCheckoutRef rejects unsupported revision grammar without starting
// Git. The daemon calls it before cache readiness, and CreateWorktree parses
// the same grammar again at the materialization boundary.
func ValidateCheckoutRef(ref string) error {
	_, err := parseRequestedRef(ref)
	return err
}

func parseRequestedRef(raw string) (requestedRef, error) {
	if raw == "" {
		return requestedRef{kind: requestedRefDefault}, nil
	}
	ref := raw
	if strings.HasPrefix(ref, "-") || containsRefControl(ref) {
		return requestedRef{}, newCheckoutError(CheckoutErrorInvalidRef, fmt.Errorf("unsafe ref syntax"))
	}
	if isHex(ref) {
		if len(ref) != 40 && len(ref) != 64 {
			return requestedRef{}, newCheckoutError(CheckoutErrorInvalidRef, fmt.Errorf("abbreviated object id"))
		}
		return requestedRef{kind: requestedRefObjectID, name: strings.ToLower(ref)}, nil
	}
	if pseudoRefPattern.MatchString(ref) {
		return requestedRef{kind: requestedRefPseudo, name: ref}, nil
	}
	if strings.HasPrefix(ref, "refs/heads/") {
		name := strings.TrimPrefix(ref, "refs/heads/")
		if !validRefName(name) {
			return requestedRef{}, newCheckoutError(CheckoutErrorInvalidRef, fmt.Errorf("invalid branch name"))
		}
		return requestedRef{kind: requestedRefBranch, name: "refs/heads/" + name}, nil
	}
	if strings.HasPrefix(ref, "refs/tags/") {
		name := strings.TrimPrefix(ref, "refs/tags/")
		if !validRefName(name) {
			return requestedRef{}, newCheckoutError(CheckoutErrorInvalidRef, fmt.Errorf("invalid tag name"))
		}
		return requestedRef{kind: requestedRefTag, name: "refs/tags/" + name}, nil
	}
	if strings.HasPrefix(ref, "refs/") || !validRefName(ref) {
		return requestedRef{}, newCheckoutError(CheckoutErrorInvalidRef, fmt.Errorf("unsupported ref namespace or syntax"))
	}
	return requestedRef{kind: requestedRefName, name: ref}, nil
}

func containsRefControl(ref string) bool {
	for _, r := range ref {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func isHex(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

// validRefName implements Git's check-ref-format restrictions without starting
// Git, so hostile input is rejected before any child process or network work.
func validRefName(name string) bool {
	if name == "" || name == "@" || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") ||
		strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") || strings.Contains(name, "//") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r) {
			return false
		}
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

type materializedRef struct {
	baseRef string
	commit  string
	cleanup func() error
}

func (m materializedRef) close() error {
	if m.cleanup != nil {
		return m.cleanup()
	}
	return nil
}

type remoteRefSource struct {
	ref      string
	objectID string
}

func materializeRequestedRef(runner gitRunner, barePath string, requested requestedRef) (materializedRef, error) {
	if requested.kind == requestedRefDefault {
		baseRef := getRemoteDefaultBranch(runner, barePath)
		if baseRef == "" {
			if runner.ctx.Err() != nil {
				return materializedRef{}, checkoutCanceled(runner.ctx.Err())
			}
			return materializedRef{}, newCheckoutError(CheckoutErrorInternal, fmt.Errorf("default branch unavailable"))
		}
		commit, err := resolveCommit(runner, barePath, baseRef)
		if err != nil {
			return materializedRef{}, checkoutMaterializationError(runner.ctx, err)
		}
		return materializedRef{baseRef: baseRef, commit: commit}, nil
	}

	if err := pruneTransientRefs(runner, barePath); err != nil {
		return materializedRef{}, checkoutMaterializationError(runner.ctx, err)
	}

	if requested.kind == requestedRefObjectID {
		return materializeObjectID(runner, barePath, requested.name)
	}

	source, err := resolveRemoteSource(runner, barePath, requested)
	if err != nil {
		return materializedRef{}, err
	}
	return fetchTransientRef(runner, barePath, source)
}

func materializeObjectID(runner gitRunner, barePath, objectID string) (materializedRef, error) {
	out, err := runner.output("-C", barePath, "rev-parse", "--show-object-format")
	if err != nil {
		return materializedRef{}, checkoutMaterializationError(runner.ctx, err)
	}
	wantLen := 40
	if strings.TrimSpace(string(out)) == "sha256" {
		wantLen = 64
	}
	if len(objectID) != wantLen {
		return materializedRef{}, newCheckoutError(CheckoutErrorInvalidRef, fmt.Errorf("object id does not match repository format"))
	}

	localRunner := runner.withoutLazyFetch()
	if commit, err := resolveCommit(localRunner, barePath, objectID); err == nil {
		return materializedRef{baseRef: commit, commit: commit}, nil
	}
	if runner.ctx.Err() != nil {
		return materializedRef{}, checkoutCanceled(runner.ctx.Err())
	}
	if err := localRunner.run("-C", barePath, "cat-file", "-e", objectID); err == nil {
		return materializedRef{}, newCheckoutError(CheckoutErrorInvalidRef, fmt.Errorf("object is not a commit"))
	}
	return fetchTransientRef(runner, barePath, remoteRefSource{ref: objectID, objectID: objectID})
}

func resolveRemoteSource(runner gitRunner, barePath string, requested requestedRef) (remoteRefSource, error) {
	var candidates []string
	switch requested.kind {
	case requestedRefName:
		candidates = []string{"refs/heads/" + requested.name, "refs/tags/" + requested.name}
	case requestedRefBranch, requestedRefTag, requestedRefPseudo:
		candidates = []string{requested.name}
	default:
		return remoteRefSource{}, newCheckoutError(CheckoutErrorInvalidRef, fmt.Errorf("unsupported ref kind"))
	}

	args := []string{"-C", barePath, "ls-remote", "--exit-code", "--refs", "origin"}
	args = append(args, candidates...)
	out, err := runner.combinedOutput(args...)
	if err != nil {
		if runner.ctx.Err() != nil {
			return remoteRefSource{}, checkoutCanceled(runner.ctx.Err())
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 2 {
			return remoteRefSource{}, newCheckoutError(CheckoutErrorRefNotFound, err)
		}
		return remoteRefSource{}, newCheckoutError(CheckoutErrorRemote, err)
	}
	found := make(map[string]string, len(candidates))
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		objectID := strings.ToLower(fields[0])
		if (len(objectID) != 40 && len(objectID) != 64) || !isHex(objectID) {
			return remoteRefSource{}, newCheckoutError(CheckoutErrorRemote, fmt.Errorf("remote returned an invalid object id"))
		}
		if previous, exists := found[fields[1]]; exists && previous != objectID {
			return remoteRefSource{}, newCheckoutError(CheckoutErrorRemote, fmt.Errorf("remote returned conflicting object ids"))
		}
		found[fields[1]] = objectID
	}
	for _, candidate := range candidates {
		if objectID, ok := found[candidate]; ok {
			return remoteRefSource{ref: candidate, objectID: objectID}, nil
		}
	}
	return remoteRefSource{}, newCheckoutError(CheckoutErrorRefNotFound, fmt.Errorf("remote returned no exact match"))
}

const transientRefNamespace = "refs/multica/checkouts/"

func fetchTransientRef(runner gitRunner, barePath string, source remoteRefSource) (materializedRef, error) {
	transientRef, err := newTransientRef()
	if err != nil {
		return materializedRef{}, newCheckoutError(CheckoutErrorInternal, err)
	}
	cleanup := func() error {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return newGitRunner(cleanupCtx).run("-C", barePath, "update-ref", "-d", transientRef)
	}
	if _, err := runner.combinedOutput(
		"-C", barePath, "fetch", "--force", "--no-tags", "origin", source.ref+":"+transientRef,
	); err != nil {
		var primary error
		if runner.ctx.Err() != nil {
			primary = checkoutCanceled(runner.ctx.Err())
		} else {
			primary = newCheckoutError(CheckoutErrorRemote, err)
		}
		return materializedRef{}, joinTransientCleanupError(primary, cleanup())
	}

	// The transient ref makes the fetched object reachable in the shared bare
	// cache, but it is not an authority for commit selection. A linked task can
	// write the same bare repository outside this process, so bind checkout to
	// the exact object ID advertised by ls-remote (or explicitly requested by
	// full object ID). A hostile rewrite can at most make checkout fail; it
	// cannot steer checkout to a different commit.
	commit, err := resolveCommit(runner.withoutLazyFetch(), barePath, source.objectID)
	if err != nil {
		var primary error
		if runner.ctx.Err() != nil {
			primary = checkoutCanceled(runner.ctx.Err())
		} else {
			primary = newCheckoutError(CheckoutErrorInvalidRef, fmt.Errorf("fetched object does not peel to a commit: %w", err))
		}
		return materializedRef{}, joinTransientCleanupError(primary, cleanup())
	}
	return materializedRef{baseRef: transientRef, commit: commit, cleanup: cleanup}, nil
}

func joinTransientCleanupError(primary, cleanupErr error) error {
	if cleanupErr == nil {
		return primary
	}
	cleanupErr = newCheckoutError(CheckoutErrorInternal, fmt.Errorf("delete transient ref: %w", cleanupErr))
	if primary == nil {
		return cleanupErr
	}
	return errors.Join(primary, cleanupErr)
}

func newTransientRef() (string, error) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("generate transient ref: %w", err)
	}
	return transientRefNamespace + hex.EncodeToString(random), nil
}

func pruneTransientRefs(runner gitRunner, barePath string) error {
	out, err := runner.output("-C", barePath, "for-each-ref", "--format=%(refname)", transientRefNamespace)
	if err != nil {
		return fmt.Errorf("list transient refs: %w", err)
	}
	for _, ref := range strings.Fields(string(out)) {
		if !strings.HasPrefix(ref, transientRefNamespace) {
			continue
		}
		if err := runner.run("-C", barePath, "update-ref", "-d", ref); err != nil {
			return fmt.Errorf("delete transient ref: %w", err)
		}
	}
	return nil
}
