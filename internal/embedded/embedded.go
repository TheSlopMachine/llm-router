// Package embedded decodes zstd-compressed assets embedded into the binary.
// Production code imports only the decoder so the linker drops encoder tables.
package embedded

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Decompress decodes a zstd payload up to maximumBytes.
func Decompress(compressed []byte, maximumBytes int64) ([]byte, error) {
	if maximumBytes <= 0 {
		return nil, fmt.Errorf("invalid maximum decompressed size %d", maximumBytes)
	}
	decoder, err := zstd.NewReader(bytes.NewReader(compressed), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, fmt.Errorf("open zstd decoder: %w", err)
	}
	defer decoder.Close()

	data, err := io.ReadAll(io.LimitReader(decoder, maximumBytes+1))
	if err != nil {
		return nil, fmt.Errorf("decompress zstd payload: %w", err)
	}
	if int64(len(data)) > maximumBytes {
		return nil, fmt.Errorf("embedded resource exceeds %d bytes", maximumBytes)
	}
	return data, nil
}

// OpenTarZstdFS decodes a zstd-compressed tar archive into a read-only in-memory
// fs.FS, enforcing maximumTotalBytes across all extracted regular files.
func OpenTarZstdFS(compressed []byte, maximumTotalBytes int64) (fs.FS, error) {
	if maximumTotalBytes <= 0 {
		return nil, fmt.Errorf("invalid maximum archive size %d", maximumTotalBytes)
	}
	decoder, err := zstd.NewReader(bytes.NewReader(compressed), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, fmt.Errorf("open zstd archive decoder: %w", err)
	}
	defer decoder.Close()

	tarReader := tar.NewReader(decoder)
	files := make(map[string][]byte)
	declaredDirectories := make(map[string]struct{})
	var totalBytes int64

	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read embedded tar archive: %w", err)
		}
		if header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if strings.HasPrefix(header.Name, "/") {
			return nil, fmt.Errorf("embedded archive entry %q uses an absolute path", header.Name)
		}
		cleaned := path.Clean(strings.TrimPrefix(header.Name, "./"))
		switch header.Typeflag {
		case tar.TypeDir:
			if cleaned == "." {
				continue
			}
			if !fs.ValidPath(cleaned) {
				return nil, fmt.Errorf("embedded archive directory %q has invalid path", header.Name)
			}
			declaredDirectories[cleaned] = struct{}{}
		case tar.TypeReg:
			if cleaned == "." || !fs.ValidPath(cleaned) {
				return nil, fmt.Errorf("embedded archive entry %q has invalid path", header.Name)
			}
			remaining := maximumTotalBytes - totalBytes
			content, err := io.ReadAll(io.LimitReader(tarReader, remaining+1))
			if err != nil {
				return nil, fmt.Errorf("read embedded archive entry %q: %w", cleaned, err)
			}
			if int64(len(content)) > remaining {
				return nil, fmt.Errorf("embedded archive exceeds %d bytes", maximumTotalBytes)
			}
			totalBytes += int64(len(content))
			files[cleaned] = content
		default:
			return nil, fmt.Errorf("embedded archive entry %q has unsupported type %d", header.Name, header.Typeflag)
		}
	}

	return newMemoryFS(files, declaredDirectories), nil
}

// MemoryFS is an immutable in-memory filesystem serving unpacked embedded assets.
type MemoryFS struct {
	files       map[string][]byte
	directories map[string][]fs.DirEntry
}

func newMemoryFS(files map[string][]byte, declaredDirectories map[string]struct{}) *MemoryFS {
	children := map[string]map[string]fs.DirEntry{
		".": {},
	}
	ensureDirectory := func(directory string) {
		for current := directory; current != "." && current != ""; current = path.Dir(current) {
			if _, exists := children[current]; !exists {
				children[current] = map[string]fs.DirEntry{}
			}
			parent := path.Dir(current)
			if _, exists := children[parent]; !exists {
				children[parent] = map[string]fs.DirEntry{}
			}
			base := path.Base(current)
			children[parent][base] = memoryDirEntry{
				info: memoryFileInfo{name: base, directory: true},
			}
		}
	}

	for directory := range declaredDirectories {
		ensureDirectory(directory)
	}
	for name, content := range files {
		parent := path.Dir(name)
		ensureDirectory(parent)
		base := path.Base(name)
		children[parent][base] = memoryDirEntry{
			info: memoryFileInfo{name: base, size: int64(len(content))},
		}
	}

	directories := make(map[string][]fs.DirEntry, len(children))
	for directory, childMap := range children {
		names := make([]string, 0, len(childMap))
		for name := range childMap {
			names = append(names, name)
		}
		sort.Strings(names)
		entries := make([]fs.DirEntry, 0, len(names))
		for _, name := range names {
			entries = append(entries, childMap[name])
		}
		directories[directory] = entries
	}

	return &MemoryFS{
		files:       files,
		directories: directories,
	}
}

// Open implements fs.FS. Regular files also implement io.ReadSeeker for http.ServeContent.
func (filesystem *MemoryFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if content, exists := filesystem.files[name]; exists {
		return &memoryFile{
			name:   path.Base(name),
			reader: bytes.NewReader(content),
			size:   int64(len(content)),
		}, nil
	}
	if entries, exists := filesystem.directories[name]; exists {
		base := name
		if name != "." {
			base = path.Base(name)
		}
		return &memoryDirectory{
			name:    base,
			entries: entries,
		}, nil
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// ReadFile implements fs.ReadFileFS.
func (filesystem *MemoryFS) ReadFile(name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readfile", Path: name, Err: fs.ErrInvalid}
	}
	content, exists := filesystem.files[name]
	if !exists {
		if _, isDirectory := filesystem.directories[name]; isDirectory {
			return nil, &fs.PathError{Op: "readfile", Path: name, Err: fs.ErrInvalid}
		}
		return nil, &fs.PathError{Op: "readfile", Path: name, Err: fs.ErrNotExist}
	}
	copied := make([]byte, len(content))
	copy(copied, content)
	return copied, nil
}

// Stat implements fs.StatFS.
func (filesystem *MemoryFS) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	if content, exists := filesystem.files[name]; exists {
		return memoryFileInfo{name: path.Base(name), size: int64(len(content))}, nil
	}
	if _, exists := filesystem.directories[name]; exists {
		base := name
		if name != "." {
			base = path.Base(name)
		}
		return memoryFileInfo{name: base, directory: true}, nil
	}
	return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
}

// ReadDir implements fs.ReadDirFS.
func (filesystem *MemoryFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	entries, exists := filesystem.directories[name]
	if !exists {
		if _, isFile := filesystem.files[name]; isFile {
			return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
		}
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	copied := make([]fs.DirEntry, len(entries))
	copy(copied, entries)
	return copied, nil
}

type memoryFile struct {
	name   string
	reader *bytes.Reader
	size   int64
	closed bool
}

func (file *memoryFile) Stat() (fs.FileInfo, error) {
	return memoryFileInfo{name: file.name, size: file.size}, nil
}

func (file *memoryFile) Read(destination []byte) (int, error) {
	if file.closed {
		return 0, &fs.PathError{Op: "read", Path: file.name, Err: fs.ErrClosed}
	}
	return file.reader.Read(destination)
}

func (file *memoryFile) Seek(offset int64, whence int) (int64, error) {
	if file.closed {
		return 0, &fs.PathError{Op: "seek", Path: file.name, Err: fs.ErrClosed}
	}
	return file.reader.Seek(offset, whence)
}

func (file *memoryFile) ReadAt(destination []byte, offset int64) (int, error) {
	if file.closed {
		return 0, &fs.PathError{Op: "readat", Path: file.name, Err: fs.ErrClosed}
	}
	return file.reader.ReadAt(destination, offset)
}

func (file *memoryFile) Close() error {
	file.closed = true
	return nil
}

type memoryDirectory struct {
	name    string
	entries []fs.DirEntry
	offset  int
	closed  bool
}

func (directory *memoryDirectory) Stat() (fs.FileInfo, error) {
	return memoryFileInfo{name: directory.name, directory: true}, nil
}

func (directory *memoryDirectory) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: directory.name, Err: fs.ErrInvalid}
}

func (directory *memoryDirectory) ReadDir(count int) ([]fs.DirEntry, error) {
	if directory.closed {
		return nil, &fs.PathError{Op: "readdir", Path: directory.name, Err: fs.ErrClosed}
	}
	if count <= 0 {
		remaining := make([]fs.DirEntry, len(directory.entries)-directory.offset)
		copy(remaining, directory.entries[directory.offset:])
		directory.offset = len(directory.entries)
		return remaining, nil
	}
	if directory.offset >= len(directory.entries) {
		return nil, io.EOF
	}
	end := min(directory.offset+count, len(directory.entries))
	batch := make([]fs.DirEntry, end-directory.offset)
	copy(batch, directory.entries[directory.offset:end])
	directory.offset = end
	return batch, nil
}

func (directory *memoryDirectory) Close() error {
	directory.closed = true
	return nil
}

type memoryDirEntry struct {
	info memoryFileInfo
}

func (entry memoryDirEntry) Name() string               { return entry.info.Name() }
func (entry memoryDirEntry) IsDir() bool                { return entry.info.IsDir() }
func (entry memoryDirEntry) Type() fs.FileMode          { return entry.info.Mode().Type() }
func (entry memoryDirEntry) Info() (fs.FileInfo, error) { return entry.info, nil }

type memoryFileInfo struct {
	name      string
	size      int64
	directory bool
}

func (info memoryFileInfo) Name() string { return info.name }
func (info memoryFileInfo) Size() int64  { return info.size }
func (info memoryFileInfo) Mode() fs.FileMode {
	if info.directory {
		return fs.ModeDir | 0o555
	}
	return 0o444
}
func (info memoryFileInfo) ModTime() time.Time { return time.Time{} }
func (info memoryFileInfo) IsDir() bool        { return info.directory }
func (info memoryFileInfo) Sys() any           { return nil }
