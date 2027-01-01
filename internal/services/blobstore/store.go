// Package blobstore holds transient binary uploads outside Lua states so
// requests stream files directly to upstream HTTP clients and Docker
// containers. Every blob carries a strict TTL and is released when its
// owning request scope ends.
package blobstore

import (
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultInlineMemoryBytes keeps small blobs in Go heap memory without
	// disk I/O. Larger blobs stream into 0600 temp files.
	DefaultInlineMemoryBytes int64 = 4 << 20
	// DefaultMaxMemoryBytes caps total RAM retained across active blobs.
	DefaultMaxMemoryBytes int64 = 256 << 20
	// DefaultMaxDiskBytes caps total temp-file bytes on disk.
	DefaultMaxDiskBytes int64 = 4 << 30
	// DefaultTTL is the hard lifetime of a blob when callers pass zero.
	DefaultTTL = 5 * time.Minute
	// MaxTTL clamps any caller-requested blob lifetime.
	MaxTTL = 15 * time.Minute
	// DefaultReapInterval controls background expiration sweeps.
	DefaultReapInterval = 30 * time.Second

	copyBufferBytes = 64 << 10
)

var (
	// ErrNotFound reports an unknown or already-expired blob identifier.
	ErrNotFound = errors.New("blob not found")
	// ErrForbidden reports an attempt to open a blob outside its owner scope.
	ErrForbidden = errors.New("blob belongs to another request")
	// ErrReleased reports an operation on a released or expired blob.
	ErrReleased = errors.New("blob has been released")
	// ErrTooLarge reports a blob exceeding the configured per-blob limit.
	ErrTooLarge = errors.New("blob exceeds size limit")
	// ErrDiskLimit reports that spilling to disk would exceed MaxDiskBytes.
	ErrDiskLimit = errors.New("blob storage disk limit reached")
	// ErrEmpty reports an empty upload when empty blobs are disallowed.
	ErrEmpty = errors.New("blob is empty")
)

// Config configures a Store instance. Zero fields use package defaults.
type Config struct {
	Dir               string
	InlineMemoryBytes int64
	MaxMemoryBytes    int64
	MaxDiskBytes      int64
	DefaultTTL        time.Duration
	MaxTTL            time.Duration
	ReapInterval      time.Duration
	Now               func() time.Time
}

// PutOptions describes one stored blob.
type PutOptions struct {
	MIME       string
	Filename   string
	MaxBytes   int64
	TTL        time.Duration
	AllowEmpty bool
}

// Meta is immutable metadata describing a blob.
type Meta struct {
	ID        string
	MIME      string
	Filename  string
	Size      int64
	SHA256    string
	Owner     string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Stats reports live usage for tests and observability.
type Stats struct {
	Count       int
	MemoryBytes int64
	DiskBytes   int64
	TempFiles   int
}

type entry struct {
	meta Meta

	// Immutable after Put finishes inserting the entry.
	data     []byte
	filePath string

	// Guarded by store.mu.
	refCount         int
	ownerPinned      bool
	deleteWhenUnused bool
	destroyed        bool
}

// Store owns transient blobs in memory and in a private temp directory.
type Store struct {
	dir               string
	inlineMemoryBytes int64
	maxMemoryBytes    int64
	maxDiskBytes      int64
	defaultTTL        time.Duration
	maxTTL            time.Duration
	reapInterval      time.Duration
	now               func() time.Time

	mu          sync.Mutex
	entries     map[string]*entry
	memoryBytes int64
	diskBytes   int64
	tempFiles   int
	closed      bool

	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}
}

// New creates a Store, cleans orphaned files from prior runs in cfg.Dir,
// and starts the background expiration reaper.
func New(cfg Config) (*Store, error) {
	if cfg.Dir == "" {
		return nil, errors.New("blobstore: directory is required")
	}
	if cfg.InlineMemoryBytes <= 0 {
		cfg.InlineMemoryBytes = DefaultInlineMemoryBytes
	}
	if cfg.MaxMemoryBytes <= 0 {
		cfg.MaxMemoryBytes = DefaultMaxMemoryBytes
	}
	if cfg.MaxDiskBytes <= 0 {
		cfg.MaxDiskBytes = DefaultMaxDiskBytes
	}
	if cfg.DefaultTTL <= 0 {
		cfg.DefaultTTL = DefaultTTL
	}
	if cfg.MaxTTL <= 0 {
		cfg.MaxTTL = MaxTTL
	}
	if cfg.DefaultTTL > cfg.MaxTTL {
		cfg.DefaultTTL = cfg.MaxTTL
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = DefaultReapInterval
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("blobstore: create directory: %w", err)
	}
	cleanDirectory(cfg.Dir)
	store := &Store{
		dir:               cfg.Dir,
		inlineMemoryBytes: cfg.InlineMemoryBytes,
		maxMemoryBytes:    cfg.MaxMemoryBytes,
		maxDiskBytes:      cfg.MaxDiskBytes,
		defaultTTL:        cfg.DefaultTTL,
		maxTTL:            cfg.MaxTTL,
		reapInterval:      cfg.ReapInterval,
		now:               cfg.Now,
		entries:           make(map[string]*entry),
		stopCh:            make(chan struct{}),
		doneCh:            make(chan struct{}),
	}
	go store.reapLoop()
	return store, nil
}

// cleanDirectory removes leftover blob files after a crash or shutdown.
func cleanDirectory(dir string) {
	items, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, item := range items {
		if item.IsDir() {
			continue
		}
		if strings.HasPrefix(item.Name(), "blob-") {
			_ = os.Remove(filepath.Join(dir, item.Name()))
		}
	}
}

func (s *Store) reapLoop() {
	defer close(s.doneCh)
	ticker := time.NewTicker(s.reapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.ReapExpired()
		}
	}
}

// ReapExpired expires blobs past ExpiresAt. Blobs with active readers are
// marked for removal when the last reader closes.
func (s *Store) ReapExpired() int {
	now := s.now()
	var paths []string
	removed := 0
	s.mu.Lock()
	for id, item := range s.entries {
		if !now.Before(item.meta.ExpiresAt) {
			item.ownerPinned = false
			item.deleteWhenUnused = true
			if item.refCount == 0 && !item.destroyed {
				paths = append(paths, s.destroyLocked(id, item))
				removed++
			}
		}
	}
	s.mu.Unlock()
	removePaths(paths)
	return removed
}

// Close stops the reaper and removes all remaining files owned by the store.
func (s *Store) Close() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
		<-s.doneCh
		var paths []string
		s.mu.Lock()
		s.closed = true
		for id, item := range s.entries {
			item.deleteWhenUnused = true
			paths = append(paths, s.destroyLocked(id, item))
		}
		s.mu.Unlock()
		removePaths(paths)
		cleanDirectory(s.dir)
	})
}

// Stats returns a snapshot of current memory and disk usage.
func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{
		Count:       len(s.entries),
		MemoryBytes: s.memoryBytes,
		DiskBytes:   s.diskBytes,
		TempFiles:   s.tempFiles,
	}
}

// Dir returns the directory holding spilled blob temp files.
func (s *Store) Dir() string { return s.dir }

func (s *Store) destroyLocked(id string, item *entry) string {
	if item.destroyed {
		return ""
	}
	item.destroyed = true
	delete(s.entries, id)
	if item.data != nil {
		s.memoryBytes -= int64(len(item.data))
		item.data = nil
	}
	if item.filePath != "" {
		path := item.filePath
		item.filePath = ""
		s.diskBytes -= item.meta.Size
		s.tempFiles--
		return path
	}
	return ""
}

func removePaths(paths []string) {
	for _, path := range paths {
		if path != "" {
			_ = os.Remove(path)
		}
	}
}

// NewScope creates an ownership scope. Closing the scope releases every blob
// pinned to it. Passing parent lets child scopes read parent blobs without
// transferring ownership.
func (s *Store) NewScope(parent *Scope) *Scope {
	return &Scope{
		id:     newID("scope_"),
		store:  s,
		parent: parent,
	}
}

// Scope tracks blobs pinned to one HTTP request or plugin invocation.
type Scope struct {
	id     string
	store  *Store
	parent *Scope

	mu     sync.Mutex
	closed bool
	blobs  []*Blob
}

// ID returns the unique scope identifier.
func (sc *Scope) ID() string { return sc.id }

// Store returns the backing store.
func (sc *Scope) Store() *Store { return sc.store }

// Owns reports whether a blob belongs to this scope or one of its ancestors.
func (sc *Scope) Owns(b *Blob) bool {
	if sc == nil || b == nil || b.entry == nil {
		return false
	}
	owner := b.entry.meta.Owner
	for current := sc; current != nil; current = current.parent {
		if current.id == owner {
			return true
		}
	}
	return false
}

// Put streams reader into the store and pins the resulting blob to this scope.
func (sc *Scope) Put(reader io.Reader, opts PutOptions) (*Blob, error) {
	return sc.store.put(sc, reader, opts)
}

// PutBytes stores an existing byte slice and pins the blob to this scope.
func (sc *Scope) PutBytes(data []byte, opts PutOptions) (*Blob, error) {
	return sc.store.put(sc, bytes.NewReader(data), opts)
}

// PutDataURL decodes a base64 data: URL directly into the store without
// buffering the full decoded payload in Lua.
func (sc *Scope) PutDataURL(raw string, opts PutOptions) (*Blob, error) {
	mime, payload, ok := ParseDataURL(raw)
	if !ok {
		return nil, errors.New("blobstore: expected a base64 data: URL")
	}
	if opts.MIME == "" {
		opts.MIME = mime
	}
	decoded := base64.NewDecoder(base64.StdEncoding, strings.NewReader(payload))
	return sc.store.put(sc, decoded, opts)
}

// Close releases all blobs pinned to this scope. Safe to call multiple times.
func (sc *Scope) Close() {
	if sc == nil {
		return
	}
	sc.mu.Lock()
	if sc.closed {
		sc.mu.Unlock()
		return
	}
	sc.closed = true
	blobs := sc.blobs
	sc.blobs = nil
	sc.mu.Unlock()
	for _, b := range blobs {
		b.Release()
	}
}

func (sc *Scope) pin(b *Blob) bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.closed {
		return false
	}
	sc.blobs = append(sc.blobs, b)
	return true
}

// ParseDataURL splits "data:<mime>;base64,<payload>" into its mime type and
// raw base64 payload.
func ParseDataURL(raw string) (mime string, payload string, ok bool) {
	if !strings.HasPrefix(raw, "data:") {
		return "", "", false
	}
	head, rest, found := strings.Cut(raw, ",")
	if !found || rest == "" {
		return "", "", false
	}
	meta, isBase64 := strings.CutSuffix(head[len("data:"):], ";base64")
	if !isBase64 {
		return "", "", false
	}
	mime = strings.TrimSpace(meta)
	if semicolon := strings.IndexByte(mime, ';'); semicolon >= 0 {
		mime = strings.TrimSpace(mime[:semicolon])
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	return mime, rest, true
}

func (s *Store) reserveDisk(delta int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrReleased
	}
	if s.diskBytes+delta > s.maxDiskBytes {
		return fmt.Errorf("%w: limit %d bytes", ErrDiskLimit, s.maxDiskBytes)
	}
	s.diskBytes += delta
	return nil
}

func (s *Store) releaseDisk(delta int64) {
	if delta == 0 {
		return
	}
	s.mu.Lock()
	s.diskBytes -= delta
	s.mu.Unlock()
}

func (s *Store) reserveMemory(delta int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.memoryBytes+delta > s.maxMemoryBytes {
		return false
	}
	s.memoryBytes += delta
	return true
}

func (s *Store) releaseMemory(delta int64) {
	if delta == 0 {
		return
	}
	s.mu.Lock()
	s.memoryBytes -= delta
	s.mu.Unlock()
}

func (s *Store) put(scope *Scope, reader io.Reader, opts PutOptions) (*Blob, error) {
	if scope == nil {
		return nil, errors.New("blobstore: scope is required")
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = s.defaultTTL
	}
	if ttl > s.maxTTL {
		ttl = s.maxTTL
	}
	mimeType := strings.TrimSpace(opts.MIME)
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	hasher := sha256.New()
	buffer := make([]byte, copyBufferBytes)
	var mem []byte
	var reservedMem int64
	var tempFile *os.File
	var tempPath string
	var reservedDisk int64
	var total int64

	cleanup := func() {
		if tempFile != nil {
			_ = tempFile.Close()
			tempFile = nil
		}
		if tempPath != "" {
			_ = os.Remove(tempPath)
			tempPath = ""
		}
		s.releaseDisk(reservedDisk)
		reservedDisk = 0
		s.releaseMemory(reservedMem)
		reservedMem = 0
		mem = nil
	}

	spillToDisk := func(extra []byte) error {
		if tempFile != nil {
			return nil
		}
		file, err := os.CreateTemp(s.dir, "blob-*")
		if err != nil {
			return fmt.Errorf("blobstore: create temp file: %w", err)
		}
		_ = file.Chmod(0o600)
		need := int64(len(mem)) + int64(len(extra))
		if err := s.reserveDisk(need); err != nil {
			path := file.Name()
			_ = file.Close()
			_ = os.Remove(path)
			return err
		}
		reservedDisk = need
		tempFile = file
		tempPath = file.Name()
		if len(mem) > 0 {
			if _, err := tempFile.Write(mem); err != nil {
				return fmt.Errorf("blobstore: spill buffer: %w", err)
			}
			s.releaseMemory(reservedMem)
			reservedMem = 0
			mem = nil
		}
		if len(extra) > 0 {
			if _, err := tempFile.Write(extra); err != nil {
				return fmt.Errorf("blobstore: write temp file: %w", err)
			}
		}
		return nil
	}

	for {
		n, readErr := reader.Read(buffer)
		if n > 0 {
			chunk := buffer[:n]
			total += int64(n)
			if opts.MaxBytes > 0 && total > opts.MaxBytes {
				cleanup()
				return nil, fmt.Errorf("%w: max %d bytes", ErrTooLarge, opts.MaxBytes)
			}
			_, _ = hasher.Write(chunk)
			if tempFile != nil {
				if err := s.reserveDisk(int64(n)); err != nil {
					cleanup()
					return nil, err
				}
				reservedDisk += int64(n)
				if _, err := tempFile.Write(chunk); err != nil {
					cleanup()
					return nil, fmt.Errorf("blobstore: write temp file: %w", err)
				}
			} else if total <= s.inlineMemoryBytes && s.reserveMemory(int64(n)) {
				reservedMem += int64(n)
				mem = append(mem, chunk...)
			} else {
				if err := spillToDisk(chunk); err != nil {
					cleanup()
					return nil, err
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			cleanup()
			return nil, fmt.Errorf("blobstore: read upload: %w", readErr)
		}
	}

	if total == 0 && !opts.AllowEmpty {
		cleanup()
		return nil, ErrEmpty
	}

	if tempFile != nil {
		if err := tempFile.Close(); err != nil {
			cleanup()
			return nil, fmt.Errorf("blobstore: close temp file: %w", err)
		}
		tempFile = nil
	}

	now := s.now()
	item := &entry{
		meta: Meta{
			ID:        newID("blob_"),
			MIME:      mimeType,
			Filename:  opts.Filename,
			Size:      total,
			SHA256:    hex.EncodeToString(hasher.Sum(nil)),
			Owner:     scope.id,
			CreatedAt: now,
			ExpiresAt: now.Add(ttl),
		},
		data:        mem,
		filePath:    tempPath,
		ownerPinned: true,
	}

	// Adjust memory accounting from chunk sum to exact final slice len.
	var memDelta int64
	if mem != nil {
		memDelta = int64(len(mem)) - reservedMem
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cleanup()
		return nil, ErrReleased
	}
	s.memoryBytes += memDelta
	if tempPath != "" {
		s.tempFiles++
	}
	s.entries[item.meta.ID] = item
	s.mu.Unlock()

	handle := &Blob{store: s, entry: item}
	if !scope.pin(handle) {
		handle.Release()
		return nil, ErrReleased
	}
	return handle, nil
}

func (s *Store) releaseRef(item *entry) {
	var path string
	s.mu.Lock()
	item.refCount--
	if item.refCount <= 0 && item.deleteWhenUnused && !item.destroyed {
		path = s.destroyLocked(item.meta.ID, item)
	}
	s.mu.Unlock()
	if path != "" {
		_ = os.Remove(path)
	}
}

func (s *Store) releaseOwner(item *entry) {
	var path string
	s.mu.Lock()
	if item.ownerPinned {
		item.ownerPinned = false
		item.deleteWhenUnused = true
		if item.refCount == 0 && !item.destroyed {
			path = s.destroyLocked(item.meta.ID, item)
		}
	}
	s.mu.Unlock()
	if path != "" {
		_ = os.Remove(path)
	}
}

// Blob is a handle to a transient upload owned by a Scope.
type Blob struct {
	store    *Store
	entry    *entry
	released atomic.Bool
}

// ID returns the opaque blob identifier.
func (b *Blob) ID() string { return b.entry.meta.ID }

// Size returns the exact byte length.
func (b *Blob) Size() int64 { return b.entry.meta.Size }

// MIME returns the normalized content type.
func (b *Blob) MIME() string { return b.entry.meta.MIME }

// Filename returns the original filename, if known.
func (b *Blob) Filename() string { return b.entry.meta.Filename }

// SHA256 returns the lowercase hex SHA-256 digest.
func (b *Blob) SHA256() string { return b.entry.meta.SHA256 }

// ExpiresAt returns the blob's hard TTL expiry.
func (b *Blob) ExpiresAt() time.Time { return b.entry.meta.ExpiresAt }

// Meta returns a copy of the blob metadata.
func (b *Blob) Meta() Meta { return b.entry.meta }

// Released reports whether this handle has released its pin.
func (b *Blob) Released() bool { return b.released.Load() }

// Release releases this handle's ownership pin. Idempotent. Active readers
// obtained via Open finish before physical removal occurs.
func (b *Blob) Release() {
	if b == nil || !b.released.CompareAndSwap(false, true) {
		return
	}
	b.store.releaseOwner(b.entry)
}

// Open returns an independent ReadSeekCloser backed by RAM or the temp file.
// The caller must close it; the blob stays alive until every reader closes.
func (b *Blob) Open() (io.ReadSeekCloser, error) {
	if b == nil || b.entry == nil {
		return nil, ErrNotFound
	}
	s := b.store
	item := b.entry
	s.mu.Lock()
	if s.closed || item.destroyed || !s.now().Before(item.meta.ExpiresAt) {
		s.mu.Unlock()
		return nil, ErrReleased
	}
	item.refCount++
	data := item.data
	filePath := item.filePath
	s.mu.Unlock()

	if filePath != "" {
		file, err := os.Open(filePath)
		if err != nil {
			s.releaseRef(item)
			return nil, fmt.Errorf("blobstore: open temp file: %w", err)
		}
		return &fileReader{file: file, store: s, entry: item}, nil
	}
	return &memReader{reader: bytes.NewReader(data), store: s, entry: item}, nil
}

// Hash computes a streaming digest ("md5", "sha1", "sha256", "sha512")
// without allocating the full blob in memory.
func (b *Blob) Hash(algorithm string) ([]byte, error) {
	var hasher hash.Hash
	switch strings.ToLower(strings.TrimSpace(algorithm)) {
	case "md5":
		hasher = md5.New()
	case "sha1":
		hasher = sha1.New()
	case "sha256":
		hasher = sha256.New()
	case "sha512":
		hasher = sha512.New()
	default:
		return nil, fmt.Errorf("blobstore: unsupported hash algorithm %q", algorithm)
	}
	reader, err := b.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	if _, err := io.CopyBuffer(hasher, reader, make([]byte, copyBufferBytes)); err != nil {
		return nil, err
	}
	return hasher.Sum(nil), nil
}

// ReadBytes reads the full blob into Go memory when Size <= maxBytes.
func (b *Blob) ReadBytes(maxBytes int64) ([]byte, error) {
	if maxBytes > 0 && b.Size() > maxBytes {
		return nil, fmt.Errorf("%w: %d bytes exceeds read limit %d", ErrTooLarge, b.Size(), maxBytes)
	}
	reader, err := b.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data := make([]byte, 0, b.Size())
	buf := bytes.NewBuffer(data)
	if _, err := io.Copy(buf, io.LimitReader(reader, b.Size()+1)); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type memReader struct {
	reader *bytes.Reader
	store  *Store
	entry  *entry
	closed atomic.Bool
}

func (r *memReader) Read(p []byte) (int, error)           { return r.reader.Read(p) }
func (r *memReader) Seek(off int64, w int) (int64, error) { return r.reader.Seek(off, w) }
func (r *memReader) Close() error {
	if r.closed.CompareAndSwap(false, true) {
		r.store.releaseRef(r.entry)
	}
	return nil
}

type fileReader struct {
	file   *os.File
	store  *Store
	entry  *entry
	closed atomic.Bool
}

func (r *fileReader) Read(p []byte) (int, error)           { return r.file.Read(p) }
func (r *fileReader) Seek(off int64, w int) (int64, error) { return r.file.Seek(off, w) }
func (r *fileReader) Close() error {
	if r.closed.CompareAndSwap(false, true) {
		err := r.file.Close()
		r.store.releaseRef(r.entry)
		return err
	}
	return nil
}

func newID(prefix string) string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic("blobstore: crypto/rand failed: " + err.Error())
	}
	return prefix + hex.EncodeToString(raw[:])
}
