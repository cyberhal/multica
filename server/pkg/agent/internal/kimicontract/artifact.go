package kimicontract

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

const (
	maxNPMTarEntries           = 1024
	maxNPMTarEntryUncompressed = 24 << 20
	maxNPMTarTotalUncompressed = 48 << 20
)

// VerifyNativeZIP proves the extracted executable identity without trusting
// archive paths or link metadata. outputPath may be empty when extraction is
// not needed for a no-prompt initialize probe.
func VerifyNativeZIP(archivePath string, artifact NativeArtifact, outputPath string) error {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open native archive: %w", err)
	}
	defer reader.Close()
	if len(reader.File) != 1 {
		return fmt.Errorf("native archive contains %d entries, want 1", len(reader.File))
	}
	entry := reader.File[0]
	mode := entry.FileInfo().Mode()
	if entry.Name != artifact.Executable || mode&os.ModeSymlink != 0 || !mode.IsRegular() || int64(entry.UncompressedSize64) != artifact.ExecutableSize {
		return fmt.Errorf("native archive has an unsafe executable entry")
	}
	input, err := entry.Open()
	if err != nil {
		return fmt.Errorf("open native executable: %w", err)
	}
	defer input.Close()
	hash := sha256.New()
	writers := []io.Writer{hash}
	var output *os.File
	if outputPath != "" {
		output, err = os.OpenFile(outputPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("create native executable: %w", err)
		}
		writers = append(writers, output)
	}
	written, copyErr := io.Copy(io.MultiWriter(writers...), io.LimitReader(input, artifact.ExecutableSize+1))
	if output != nil {
		if err := output.Close(); err != nil && copyErr == nil {
			copyErr = err
		}
	}
	if copyErr != nil {
		if outputPath != "" {
			_ = os.Remove(outputPath)
		}
		return fmt.Errorf("read native executable: %w", copyErr)
	}
	if written != artifact.ExecutableSize || hex.EncodeToString(hash.Sum(nil)) != artifact.ExecutableSHA256 {
		if outputPath != "" {
			_ = os.Remove(outputPath)
		}
		return fmt.Errorf("native executable does not match checked-in identity")
	}
	if outputPath != "" {
		if err := os.Chmod(outputPath, 0o700); err != nil {
			_ = os.Remove(outputPath)
			return fmt.Errorf("mark native executable runnable: %w", err)
		}
	}
	return nil
}

// VerifyNPMTarball validates every archive path/type and independently proves
// the exact package manifest and executable entrypoint bytes.
func VerifyNPMTarball(archivePath string, fixture Fixture) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open npm tarball: %w", err)
	}
	defer file.Close()
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("open npm gzip stream: %w", err)
	}
	defer gzipReader.Close()
	tarReader := tar.NewReader(gzipReader)
	foundManifest := false
	foundEntrypoint := false
	entries := 0
	var totalUncompressed int64
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read npm tarball: %w", err)
		}
		entries++
		if entries > maxNPMTarEntries {
			return fmt.Errorf("npm tarball exceeds the entry budget")
		}
		totalUncompressed, err = addNPMTarEntrySize(totalUncompressed, header.Size)
		if err != nil {
			return err
		}
		cleanName := strings.TrimSuffix(header.Name, "/")
		if path.Clean(cleanName) != cleanName || (cleanName != "package" && !strings.HasPrefix(cleanName, "package/")) || strings.HasPrefix(header.Name, "/") {
			return fmt.Errorf("npm tarball contains an unsafe path")
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA && header.Typeflag != tar.TypeDir {
			return fmt.Errorf("npm tarball contains a link or unsupported entry")
		}
		if header.Typeflag == tar.TypeDir && header.Size != 0 {
			return fmt.Errorf("npm tarball contains a directory with data")
		}
		switch header.Name {
		case "package/" + fixture.NPM.Manifest.Path:
			if foundManifest {
				return fmt.Errorf("npm tarball contains duplicate package manifest")
			}
			if err := verifyTarEntry(tarReader, header.Size, fixture.NPM.Manifest.Size, fixture.NPM.Manifest.SHA256); err != nil {
				return fmt.Errorf("verify npm manifest: %w", err)
			}
			foundManifest = true
		case "package/" + fixture.NPM.Entrypoint.Path:
			if foundEntrypoint {
				return fmt.Errorf("npm tarball contains duplicate entrypoint")
			}
			if err := verifyTarEntry(tarReader, header.Size, fixture.NPM.Entrypoint.Size, fixture.NPM.Entrypoint.SHA256); err != nil {
				return fmt.Errorf("verify npm entrypoint: %w", err)
			}
			foundEntrypoint = true
		}
	}
	if !foundManifest || !foundEntrypoint {
		return fmt.Errorf("npm tarball is missing its manifest or entrypoint")
	}
	return nil
}

func addNPMTarEntrySize(total, size int64) (int64, error) {
	if size < 0 || size > maxNPMTarEntryUncompressed {
		return 0, fmt.Errorf("npm tarball entry exceeds the uncompressed size budget")
	}
	if total < 0 || total > maxNPMTarTotalUncompressed-size {
		return 0, fmt.Errorf("npm tarball exceeds the total uncompressed size budget")
	}
	return total + size, nil
}

func verifyTarEntry(reader io.Reader, headerSize, expectedSize int64, expectedSHA256 string) error {
	if headerSize != expectedSize {
		return fmt.Errorf("entry size = %d, want %d", headerSize, expectedSize)
	}
	hash := sha256.New()
	written, err := io.Copy(hash, io.LimitReader(reader, expectedSize+1))
	if err != nil {
		return err
	}
	if written != expectedSize || hex.EncodeToString(hash.Sum(nil)) != expectedSHA256 {
		return fmt.Errorf("entry does not match checked-in identity")
	}
	return nil
}
