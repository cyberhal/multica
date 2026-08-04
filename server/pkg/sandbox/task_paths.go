// Package sandbox owns provider-neutral, daemon-validated sandbox inputs.
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// TaskPaths is the immutable canonical filesystem contract for one task.
// Callers construct it only after materializing every required directory.
type TaskPaths struct {
	workDir       string
	taskHome      string
	taskTemp      string
	controlDir    string
	taskStateDir  string
	issueStateDir string
}

// TaskPathInput is the complete, closed filesystem projection for one task.
// All required directories must already exist; IssueStateDir is optional.
type TaskPathInput struct {
	WorkDir       string
	TaskHome      string
	TaskTemp      string
	ControlDir    string
	TaskStateDir  string
	IssueStateDir string
}

// NewTaskPaths canonicalizes and validates a closed set of non-overlapping
// task directories. IssueStateDir is optional and is omitted when empty.
func NewTaskPaths(input TaskPathInput) (TaskPaths, error) {
	named := []struct {
		name     string
		path     string
		optional bool
	}{
		{name: "WorkDir", path: input.WorkDir},
		{name: "TaskHome", path: input.TaskHome},
		{name: "TaskTemp", path: input.TaskTemp},
		{name: "ControlDir", path: input.ControlDir},
		{name: "TaskStateDir", path: input.TaskStateDir},
		{name: "IssueStateDir", path: input.IssueStateDir, optional: true},
	}
	canonical := make(map[string]string, len(named))
	for _, item := range named {
		if item.optional && strings.TrimSpace(item.path) == "" {
			continue
		}
		path, err := canonicalTaskDirectory(item.path)
		if err != nil {
			return TaskPaths{}, fmt.Errorf("sandbox task path %s: %w", item.name, err)
		}
		canonical[item.name] = path
	}

	for leftIndex, left := range named {
		leftPath, ok := canonical[left.name]
		if !ok {
			continue
		}
		for _, right := range named[leftIndex+1:] {
			rightPath, ok := canonical[right.name]
			if !ok {
				continue
			}
			overlap, err := pathsOverlap(leftPath, rightPath)
			if err != nil {
				return TaskPaths{}, fmt.Errorf("compare sandbox task paths %s=%q and %s=%q: %w", left.name, leftPath, right.name, rightPath, err)
			}
			if overlap {
				return TaskPaths{}, fmt.Errorf("sandbox task paths %s=%q and %s=%q overlap or alias", left.name, leftPath, right.name, rightPath)
			}
		}
	}

	return TaskPaths{
		workDir:       canonical["WorkDir"],
		taskHome:      canonical["TaskHome"],
		taskTemp:      canonical["TaskTemp"],
		controlDir:    canonical["ControlDir"],
		taskStateDir:  canonical["TaskStateDir"],
		issueStateDir: canonical["IssueStateDir"],
	}, nil
}

func (p TaskPaths) WorkDir() string      { return p.workDir }
func (p TaskPaths) TaskHome() string     { return p.taskHome }
func (p TaskPaths) TaskTemp() string     { return p.taskTemp }
func (p TaskPaths) ControlDir() string   { return p.controlDir }
func (p TaskPaths) TaskStateDir() string { return p.taskStateDir }

func (p TaskPaths) IssueStateDir() (string, bool) {
	return p.issueStateDir, p.issueStateDir != ""
}

// WritableRoots returns a copy in stable policy order. ControlDir is
// intentionally absent.
func (p TaskPaths) WritableRoots() []string {
	roots := []string{p.workDir, p.taskHome, p.taskTemp, p.taskStateDir}
	if p.issueStateDir != "" {
		roots = append(roots, p.issueStateDir)
	}
	return roots
}

func canonicalTaskDirectory(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("path is empty")
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("path %q is not absolute", path)
	}
	clean := filepath.Clean(path)
	leafInfo, err := os.Lstat(clean)
	if err != nil {
		return "", err
	}
	if leafInfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("path %q is a symlink", clean)
	}
	canonical, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", err
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("path %q is not a directory", canonical)
	}
	if canonical == string(filepath.Separator) {
		return "", errors.New("filesystem root is not a task directory")
	}
	if err := requireCurrentUserOwner(info); err != nil {
		return "", fmt.Errorf("path %q: %w", canonical, err)
	}
	return filepath.Clean(canonical), nil
}

func pathsOverlap(left, right string) (bool, error) {
	leftContains, err := filesystemPathContains(left, right)
	if err != nil || leftContains {
		return leftContains, err
	}
	return filesystemPathContains(right, left)
}

func filesystemPathContains(root, candidate string) (bool, error) {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return false, err
	}
	current := candidate
	for {
		currentInfo, err := os.Stat(current)
		if err != nil {
			return false, err
		}
		if os.SameFile(rootInfo, currentInfo) {
			return true, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false, nil
		}
		current = parent
	}
}
