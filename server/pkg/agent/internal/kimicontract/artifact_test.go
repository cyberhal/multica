package kimicontract

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKimi032ContractNativeExtractionBoundary(t *testing.T) {
	executable := []byte("native-kimi")
	artifact := NativeArtifact{
		Executable:       "kimi",
		ExecutableSize:   int64(len(executable)),
		ExecutableSHA256: sha256Hex(executable),
	}
	t.Run("exact regular executable", func(t *testing.T) {
		archivePath := writeNativeZIP(t, []zipTestEntry{{name: "kimi", mode: 0o755, content: executable}})
		outputPath := filepath.Join(t.TempDir(), "kimi")
		if err := VerifyNativeZIP(archivePath, artifact, outputPath); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(outputPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(executable) {
			t.Fatalf("extracted executable = %q", got)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		archivePath := writeNativeZIP(t, []zipTestEntry{{name: "kimi", mode: os.ModeSymlink | 0o777, content: []byte("target")}})
		if err := VerifyNativeZIP(archivePath, artifact, ""); err == nil || !strings.Contains(err.Error(), "unsafe") {
			t.Fatalf("VerifyNativeZIP(symlink) error = %v", err)
		}
	})
	t.Run("extra entry", func(t *testing.T) {
		archivePath := writeNativeZIP(t, []zipTestEntry{{name: "kimi", mode: 0o755, content: executable}, {name: "../escape", mode: 0o644, content: []byte("escape")}})
		if err := VerifyNativeZIP(archivePath, artifact, ""); err == nil || !strings.Contains(err.Error(), "entries") {
			t.Fatalf("VerifyNativeZIP(extra entry) error = %v", err)
		}
	})
	t.Run("content drift", func(t *testing.T) {
		archivePath := writeNativeZIP(t, []zipTestEntry{{name: "kimi", mode: 0o755, content: []byte("native-kimj")}})
		outputPath := filepath.Join(t.TempDir(), "kimi")
		if err := VerifyNativeZIP(archivePath, artifact, outputPath); err == nil || !strings.Contains(err.Error(), "identity") {
			t.Fatalf("VerifyNativeZIP(content drift) error = %v", err)
		}
		if _, err := os.Lstat(outputPath); !os.IsNotExist(err) {
			t.Fatalf("unverified executable was published: %v", err)
		}
	})
}

func TestKimi032ContractNPMExtractionBoundary(t *testing.T) {
	manifest := []byte(`{"name":"@moonshot-ai/kimi-code","version":"0.32.0","bin":{"kimi":"dist/main.mjs"}}`)
	entrypoint := []byte("npm-kimi")
	fixture := Fixture{NPM: NPMArtifact{
		Manifest:   NPMManifest{Path: "package.json", Size: int64(len(manifest)), SHA256: sha256Hex(manifest)},
		Entrypoint: NPMEntrypoint{Path: "dist/main.mjs", Size: int64(len(entrypoint)), SHA256: sha256Hex(entrypoint)},
	}}
	valid := []tarTestEntry{
		{name: "package/package.json", typeflag: tar.TypeReg, content: manifest},
		{name: "package/dist/main.mjs", typeflag: tar.TypeReg, content: entrypoint},
	}
	if err := VerifyNPMTarball(writeNPMTarball(t, valid), fixture); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		entries []tarTestEntry
		want    string
	}{
		{name: "link", entries: append(append([]tarTestEntry(nil), valid...), tarTestEntry{name: "package/link", typeflag: tar.TypeSymlink, linkname: "../outside"}), want: "link"},
		{name: "traversal", entries: append(append([]tarTestEntry(nil), valid...), tarTestEntry{name: "package/../outside", typeflag: tar.TypeReg, content: []byte("escape")}), want: "unsafe path"},
		{name: "duplicate manifest", entries: append(append([]tarTestEntry(nil), valid...), valid[0]), want: "duplicate"},
		{name: "missing entrypoint", entries: valid[:1], want: "missing"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := VerifyNPMTarball(writeNPMTarball(t, test.entries), fixture); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("VerifyNPMTarball() error = %v, want %q", err, test.want)
			}
		})
	}

	t.Run("unknown entry declared-size bomb", func(t *testing.T) {
		archivePath := writeNPMTarballWithDeclaredSize(t, "package/unrelated.bin", maxNPMTarEntryUncompressed+1)
		if err := VerifyNPMTarball(archivePath, fixture); err == nil || !strings.Contains(err.Error(), "entry exceeds") {
			t.Fatalf("VerifyNPMTarball(declared-size bomb) error = %v", err)
		}
	})
	t.Run("aggregate uncompressed bomb", func(t *testing.T) {
		chunk := make([]byte, 17<<20)
		entries := []tarTestEntry{
			{name: "package/unknown-a", typeflag: tar.TypeReg, content: chunk},
			{name: "package/unknown-b", typeflag: tar.TypeReg, content: chunk},
			{name: "package/unknown-c", typeflag: tar.TypeReg, content: chunk},
		}
		if err := VerifyNPMTarball(writeNPMTarball(t, entries), fixture); err == nil || !strings.Contains(err.Error(), "total uncompressed") {
			t.Fatalf("VerifyNPMTarball(aggregate bomb) error = %v", err)
		}
	})
	t.Run("entry count bomb", func(t *testing.T) {
		entries := make([]tarTestEntry, maxNPMTarEntries+1)
		for index := range entries {
			entries[index] = tarTestEntry{name: fmt.Sprintf("package/d%04d/", index), typeflag: tar.TypeDir}
		}
		if err := VerifyNPMTarball(writeNPMTarball(t, entries), fixture); err == nil || !strings.Contains(err.Error(), "entry budget") {
			t.Fatalf("VerifyNPMTarball(entry count bomb) error = %v", err)
		}
	})
	t.Run("negative and overflowing budgets", func(t *testing.T) {
		for _, test := range []struct {
			total int64
			size  int64
		}{
			{size: -1},
			{total: maxNPMTarTotalUncompressed - 1, size: 2},
			{total: int64(^uint64(0) >> 1), size: 1},
		} {
			if _, err := addNPMTarEntrySize(test.total, test.size); err == nil {
				t.Fatalf("addNPMTarEntrySize(%d, %d) accepted an invalid budget", test.total, test.size)
			}
		}
	})
}

type zipTestEntry struct {
	name    string
	mode    os.FileMode
	content []byte
}

func writeNativeZIP(t *testing.T, entries []zipTestEntry) string {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), "native.zip")
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Store}
		header.SetMode(entry.mode)
		entryWriter, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entryWriter.Write(entry.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return archivePath
}

type tarTestEntry struct {
	name     string
	typeflag byte
	linkname string
	content  []byte
}

func writeNPMTarball(t *testing.T, entries []tarTestEntry) string {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), "package.tgz")
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Typeflag: entry.typeflag, Linkname: entry.linkname, Mode: 0o644, Size: int64(len(entry.content))}
		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if len(entry.content) != 0 {
			if _, err := tarWriter.Write(entry.content); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return archivePath
}

func writeNPMTarballWithDeclaredSize(t *testing.T, name string, size int64) string {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), "declared-size.tgz")
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	if err := tarWriter.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: size}); err != nil {
		t.Fatal(err)
	}
	// Leave the declared body unwritten: the verifier must reject the header
	// before attempting to expand attacker-controlled content.
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return archivePath
}

func sha256Hex(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}
