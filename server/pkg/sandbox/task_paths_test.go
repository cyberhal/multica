package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewTaskPathsReturnsCanonicalClosedProjection(t *testing.T) {
	roots := distinctTaskDirectories(t, 6)
	paths, err := NewTaskPaths(taskPathInput(roots, true))
	if err != nil {
		t.Fatal(err)
	}
	writable := paths.WritableRoots()
	want := []string{roots[0], roots[1], roots[2], roots[4], roots[5]}
	if strings.Join(writable, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("WritableRoots() = %#v, want %#v", writable, want)
	}
	writable[0] = "mutated"
	if paths.WorkDir() != roots[0] || paths.ControlDir() != roots[3] || paths.WritableRoots()[0] != roots[0] {
		t.Fatalf("TaskPaths projection was mutable: %#v", paths.WritableRoots())
	}
}

func TestNewTaskPathsAllowsMissingIssueState(t *testing.T) {
	roots := distinctTaskDirectories(t, 5)
	paths, err := NewTaskPaths(taskPathInput(roots, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := paths.IssueStateDir(); ok || len(paths.WritableRoots()) != 4 {
		t.Fatalf("optional issue state was not omitted: %#v", paths.WritableRoots())
	}
}

func TestNewTaskPathsRejectsInvalidOrOverlappingInputs(t *testing.T) {
	t.Run("relative", func(t *testing.T) {
		roots := distinctTaskDirectories(t, 5)
		input := taskPathInput(roots, false)
		input.WorkDir = "relative"
		_, err := NewTaskPaths(input)
		if err == nil || !strings.Contains(err.Error(), "not absolute") {
			t.Fatalf("NewTaskPaths() error = %v", err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		roots := distinctTaskDirectories(t, 5)
		input := taskPathInput(roots, false)
		input.WorkDir = filepath.Join(t.TempDir(), "missing")
		_, err := NewTaskPaths(input)
		if err == nil {
			t.Fatal("NewTaskPaths() accepted missing WorkDir")
		}
	})
	t.Run("file", func(t *testing.T) {
		roots := distinctTaskDirectories(t, 5)
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		input := taskPathInput(roots, false)
		input.WorkDir = file
		_, err := NewTaskPaths(input)
		if err == nil || !strings.Contains(err.Error(), "not a directory") {
			t.Fatalf("NewTaskPaths() error = %v", err)
		}
	})
	t.Run("canonical alias", func(t *testing.T) {
		roots := distinctTaskDirectories(t, 5)
		alias := filepath.Join(t.TempDir(), "alias")
		if err := os.Symlink(roots[0], alias); err != nil {
			t.Fatal(err)
		}
		input := taskPathInput(roots, false)
		input.TaskHome = alias
		_, err := NewTaskPaths(input)
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("NewTaskPaths() error = %v", err)
		}
	})
	t.Run("nested", func(t *testing.T) {
		roots := distinctTaskDirectories(t, 4)
		nested := filepath.Join(roots[0], "nested")
		if err := os.Mkdir(nested, 0o700); err != nil {
			t.Fatal(err)
		}
		input := TaskPathInput{
			WorkDir: roots[0], TaskHome: nested, TaskTemp: roots[1],
			ControlDir: roots[2], TaskStateDir: roots[3],
		}
		_, err := NewTaskPaths(input)
		if err == nil || !strings.Contains(err.Error(), "overlap or alias") {
			t.Fatalf("NewTaskPaths() error = %v", err)
		}
	})
	t.Run("duplicate", func(t *testing.T) {
		roots := distinctTaskDirectories(t, 5)
		input := taskPathInput(roots, false)
		input.TaskHome = input.WorkDir
		_, err := NewTaskPaths(input)
		if err == nil || !strings.Contains(err.Error(), "overlap or alias") {
			t.Fatalf("NewTaskPaths() error = %v", err)
		}
	})
}

func TestNewTaskPathsRejectsCaseVariantAncestorAlias(t *testing.T) {
	caseRootParent := t.TempDir()
	caseRoot := filepath.Join(caseRootParent, "TaskCaseRoot")
	nested := filepath.Join(caseRoot, "nested")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	caseVariant := filepath.Join(caseRootParent, "taskcaseroot", "nested")
	variantInfo, err := os.Stat(caseVariant)
	if os.IsNotExist(err) {
		t.Skip("filesystem is case-sensitive")
	}
	if err != nil {
		t.Fatal(err)
	}
	nestedInfo, err := os.Stat(nested)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(variantInfo, nestedInfo) {
		t.Skip("case variant does not resolve to the same directory")
	}
	roots := distinctTaskDirectories(t, 4)
	_, err = NewTaskPaths(TaskPathInput{
		WorkDir: caseRoot, TaskHome: roots[0], TaskTemp: roots[1],
		ControlDir: caseVariant, TaskStateDir: roots[2], IssueStateDir: roots[3],
	})
	if err == nil || !strings.Contains(err.Error(), "overlap or alias") {
		t.Fatalf("NewTaskPaths() error = %v, want case-variant overlap rejection", err)
	}
}

func taskPathInput(roots []string, includeIssue bool) TaskPathInput {
	input := TaskPathInput{
		WorkDir: roots[0], TaskHome: roots[1], TaskTemp: roots[2],
		ControlDir: roots[3], TaskStateDir: roots[4],
	}
	if includeIssue {
		input.IssueStateDir = roots[5]
	}
	return input
}

func distinctTaskDirectories(t *testing.T, count int) []string {
	t.Helper()
	root := t.TempDir()
	result := make([]string, count)
	for index := range result {
		path := filepath.Join(root, "root-"+string(rune('a'+index)))
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		result[index] = canonical
	}
	return result
}
