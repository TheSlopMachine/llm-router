package shared

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/klauspost/compress/zstd"
)

func newZstdEncoder(output io.Writer) (*zstd.Encoder, error) {
	return zstd.NewWriter(
		output,
		zstd.WithEncoderLevel(zstd.SpeedBestCompression),
		zstd.WithEncoderConcurrency(1),
	)
}

// CompressZstd compresses data deterministically with zstd best compression.
func CompressZstd(data []byte) ([]byte, error) {
	var buffer bytes.Buffer
	encoder, err := newZstdEncoder(&buffer)
	if err != nil {
		return nil, fmt.Errorf("create zstd encoder: %w", err)
	}
	if _, err := encoder.Write(data); err != nil {
		encoder.Close()
		return nil, fmt.Errorf("compress zstd payload: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("finalize zstd payload: %w", err)
	}
	return buffer.Bytes(), nil
}

// CompressFileZstd writes source compressed with zstd to destination atomically.
func CompressFileZstd(source, destination string) error {
	inputFile, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open %s: %w", source, err)
	}
	defer inputFile.Close()

	if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(destination), err)
	}
	partial := destination + ".partial"
	outputFile, err := os.Create(partial)
	if err != nil {
		return fmt.Errorf("create %s: %w", partial, err)
	}
	cleanup := func(cause error) error {
		outputFile.Close()
		_ = os.Remove(partial)
		return cause
	}

	encoder, err := newZstdEncoder(outputFile)
	if err != nil {
		return cleanup(fmt.Errorf("create zstd encoder: %w", err))
	}
	if _, err := io.Copy(encoder, inputFile); err != nil {
		encoder.Close()
		return cleanup(fmt.Errorf("compress %s: %w", source, err))
	}
	if err := encoder.Close(); err != nil {
		return cleanup(fmt.Errorf("finalize %s: %w", partial, err))
	}
	if err := outputFile.Close(); err != nil {
		_ = os.Remove(partial)
		return fmt.Errorf("write %s: %w", partial, err)
	}
	return os.Rename(partial, destination)
}

// PackDirectoryTarZstd packs every regular file under sourceDirectory into a
// deterministic tar.zst archive at destination.
func PackDirectoryTarZstd(sourceDirectory, destination string) error {
	var relativePaths []string
	err := filepath.WalkDir(sourceDirectory, func(path string, entry fs.DirEntry, walkError error) error {
		if walkError != nil {
			return walkError
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unsupported non-regular asset %s", path)
		}
		relative, err := filepath.Rel(sourceDirectory, path)
		if err != nil {
			return err
		}
		relativePaths = append(relativePaths, filepath.ToSlash(relative))
		return nil
	})
	if err != nil {
		return fmt.Errorf("scan %s: %w", sourceDirectory, err)
	}
	sort.Strings(relativePaths)

	files := make(map[string][]byte, len(relativePaths))
	for _, relative := range relativePaths {
		diskPath := filepath.Join(sourceDirectory, filepath.FromSlash(relative))
		content, err := os.ReadFile(diskPath)
		if err != nil {
			return fmt.Errorf("read %s: %w", diskPath, err)
		}
		files[relative] = content
	}
	return PackFilesTarZstd(files, destination)
}

// PackFilesTarZstd writes files into a deterministic tar.zst archive at destination.
func PackFilesTarZstd(files map[string][]byte, destination string) error {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(destination), err)
	}
	partial := destination + ".partial"
	outputFile, err := os.Create(partial)
	if err != nil {
		return fmt.Errorf("create %s: %w", partial, err)
	}
	cleanup := func(cause error) error {
		outputFile.Close()
		_ = os.Remove(partial)
		return cause
	}

	encoder, err := newZstdEncoder(outputFile)
	if err != nil {
		return cleanup(fmt.Errorf("create zstd encoder: %w", err))
	}
	tarWriter := tar.NewWriter(encoder)
	for _, name := range names {
		content := files[name]
		header := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
			ModTime:  time.Unix(0, 0),
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			tarWriter.Close()
			encoder.Close()
			return cleanup(fmt.Errorf("write tar header %s: %w", name, err))
		}
		if _, err := tarWriter.Write(content); err != nil {
			tarWriter.Close()
			encoder.Close()
			return cleanup(fmt.Errorf("write tar entry %s: %w", name, err))
		}
	}
	if err := tarWriter.Close(); err != nil {
		encoder.Close()
		return cleanup(fmt.Errorf("close tar archive: %w", err))
	}
	if err := encoder.Close(); err != nil {
		return cleanup(fmt.Errorf("close zstd archive: %w", err))
	}
	if err := outputFile.Close(); err != nil {
		_ = os.Remove(partial)
		return fmt.Errorf("write %s: %w", partial, err)
	}
	return os.Rename(partial, destination)
}
