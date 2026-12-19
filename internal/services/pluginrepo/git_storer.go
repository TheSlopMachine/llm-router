package pluginrepo

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/storage"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// sqliteGitStorer implements go-git's storage.Storer directly on cache.db
// tables scoped by repoID. No working tree or external git directory is used.
type sqliteGitStorer struct {
	cache  *gorm.DB
	repoID string

	mu  sync.Mutex
	cfg *config.Config
	idx *index.Index
	ctx context.Context
}

func newSQLiteGitStorer(ctx context.Context, cache *gorm.DB, repoID string) *sqliteGitStorer {
	if ctx == nil {
		ctx = context.Background()
	}
	return &sqliteGitStorer{
		cache:  cache,
		repoID: repoID,
		cfg:    config.NewConfig(),
		idx:    &index.Index{Version: 2},
		ctx:    ctx,
	}
}

func (s *sqliteGitStorer) NewEncodedObject() plumbing.EncodedObject {
	return &plumbing.MemoryObject{}
}

// maxGitObjectBytes bounds a single git object read or decompressed from SQLite.
const maxGitObjectBytes = 16 << 20

func (s *sqliteGitStorer) SetEncodedObject(obj plumbing.EncodedObject) (plumbing.Hash, error) {
	if obj.Type() == plumbing.OFSDeltaObject || obj.Type() == plumbing.REFDeltaObject {
		return plumbing.ZeroHash, plumbing.ErrInvalidType
	}
	reader, err := obj.Reader()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	defer reader.Close()
	raw, err := io.ReadAll(io.LimitReader(reader, maxGitObjectBytes+1))
	if err != nil {
		return plumbing.ZeroHash, err
	}
	if len(raw) > maxGitObjectBytes {
		return plumbing.ZeroHash, fmt.Errorf("git object exceeds %d bytes", maxGitObjectBytes)
	}
	hash := obj.Hash()
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	if _, err := zw.Write(raw); err != nil {
		_ = zw.Close()
		return plumbing.ZeroHash, err
	}
	if err := zw.Close(); err != nil {
		return plumbing.ZeroHash, err
	}
	row := record.PluginRepoGitObject{
		RepoID:     s.repoID,
		Hash:       hash.String(),
		ObjectType: int8(obj.Type()),
		Size:       obj.Size(),
		Data:       compressed.Bytes(),
	}
	if err := query.Create(s.ctx, s.cache, &row, clause.OnConflict{DoNothing: true}); err != nil {
		return plumbing.ZeroHash, err
	}
	return hash, nil
}

func (s *sqliteGitStorer) EncodedObject(t plumbing.ObjectType, h plumbing.Hash) (plumbing.EncodedObject, error) {
	row, err := query.First[record.PluginRepoGitObject](
		s.ctx, s.cache,
		clause.Eq{Column: "repo_id", Value: s.repoID},
		clause.Eq{Column: "hash", Value: h.String()},
	)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, plumbing.ErrObjectNotFound
		}
		return nil, err
	}
	objType := plumbing.ObjectType(row.ObjectType)
	if t != plumbing.AnyObject && objType != t {
		return nil, plumbing.ErrObjectNotFound
	}
	return decodeStoredGitObject(objType, row.Size, row.Data)
}

func decodeStoredGitObject(objType plumbing.ObjectType, size int64, compressed []byte) (plumbing.EncodedObject, error) {
	if size < 0 || size > maxGitObjectBytes {
		return nil, fmt.Errorf("stored git object size %d exceeds limit %d", size, maxGitObjectBytes)
	}
	zr, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	raw, err := io.ReadAll(io.LimitReader(zr, maxGitObjectBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxGitObjectBytes {
		return nil, fmt.Errorf("decompressed git object exceeds %d bytes", maxGitObjectBytes)
	}
	obj := &plumbing.MemoryObject{}
	obj.SetType(objType)
	obj.SetSize(size)
	if _, err := obj.Write(raw); err != nil {
		return nil, err
	}
	return obj, nil
}

func (s *sqliteGitStorer) IterEncodedObjects(t plumbing.ObjectType) (storer.EncodedObjectIter, error) {
	clauses := []clause.Expression{clause.Eq{Column: "repo_id", Value: s.repoID}}
	if t != plumbing.AnyObject {
		clauses = append(clauses, clause.Eq{Column: "object_type", Value: int8(t)})
	}
	rows, err := query.Find[record.PluginRepoGitObject](s.ctx, s.cache, clauses...)
	if err != nil {
		return nil, err
	}
	objects := make([]plumbing.EncodedObject, 0, len(rows))
	for _, row := range rows {
		obj, err := decodeStoredGitObject(plumbing.ObjectType(row.ObjectType), row.Size, row.Data)
		if err != nil {
			return nil, err
		}
		objects = append(objects, obj)
	}
	return storer.NewEncodedObjectSliceIter(objects), nil
}

func (s *sqliteGitStorer) HasEncodedObject(h plumbing.Hash) error {
	count, err := query.Count[record.PluginRepoGitObject](
		s.ctx, s.cache,
		clause.Eq{Column: "repo_id", Value: s.repoID},
		clause.Eq{Column: "hash", Value: h.String()},
	)
	if err != nil {
		return err
	}
	if count == 0 {
		return plumbing.ErrObjectNotFound
	}
	return nil
}

func (s *sqliteGitStorer) EncodedObjectSize(h plumbing.Hash) (int64, error) {
	row, err := query.First[record.PluginRepoGitObject](
		s.ctx, s.cache,
		clause.Eq{Column: "repo_id", Value: s.repoID},
		clause.Eq{Column: "hash", Value: h.String()},
	)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, plumbing.ErrObjectNotFound
		}
		return 0, err
	}
	return row.Size, nil
}

func (s *sqliteGitStorer) SetReference(ref *plumbing.Reference) error {
	if ref == nil {
		return nil
	}
	row := record.PluginRepoGitRef{
		RepoID: s.repoID,
		Name:   ref.Name().String(),
	}
	if ref.Type() == plumbing.SymbolicReference {
		row.Kind = "symbolic"
		row.Target = ref.Target().String()
	} else {
		row.Kind = "hash"
		row.Target = ref.Hash().String()
	}
	return query.Create(s.ctx, s.cache, &row, clause.OnConflict{UpdateAll: true})
}

func (s *sqliteGitStorer) CheckAndSetReference(newRef, oldRef *plumbing.Reference) error {
	if newRef == nil {
		return nil
	}
	if oldRef != nil {
		current, err := s.Reference(newRef.Name())
		if err != nil && !errors.Is(err, plumbing.ErrReferenceNotFound) {
			return err
		}
		if err == nil && current.Hash() != oldRef.Hash() {
			return storage.ErrReferenceHasChanged
		}
	}
	return s.SetReference(newRef)
}

func (s *sqliteGitStorer) Reference(name plumbing.ReferenceName) (*plumbing.Reference, error) {
	row, err := query.First[record.PluginRepoGitRef](
		s.ctx, s.cache,
		clause.Eq{Column: "repo_id", Value: s.repoID},
		clause.Eq{Column: "name", Value: name.String()},
	)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, plumbing.ErrReferenceNotFound
		}
		return nil, err
	}
	return rowToReference(row), nil
}

func rowToReference(row record.PluginRepoGitRef) *plumbing.Reference {
	name := plumbing.ReferenceName(row.Name)
	if row.Kind == "symbolic" {
		return plumbing.NewSymbolicReference(name, plumbing.ReferenceName(row.Target))
	}
	return plumbing.NewHashReference(name, plumbing.NewHash(row.Target))
}

func (s *sqliteGitStorer) IterReferences() (storer.ReferenceIter, error) {
	rows, err := query.Find[record.PluginRepoGitRef](
		s.ctx, s.cache,
		clause.Eq{Column: "repo_id", Value: s.repoID},
	)
	if err != nil {
		return nil, err
	}
	refs := make([]*plumbing.Reference, 0, len(rows))
	for _, row := range rows {
		refs = append(refs, rowToReference(row))
	}
	return storer.NewReferenceSliceIter(refs), nil
}

func (s *sqliteGitStorer) RemoveReference(name plumbing.ReferenceName) error {
	_, err := query.Delete[record.PluginRepoGitRef](
		s.ctx, s.cache,
		clause.Eq{Column: "repo_id", Value: s.repoID},
		clause.Eq{Column: "name", Value: name.String()},
	)
	return err
}

func (s *sqliteGitStorer) CountLooseRefs() (int, error) {
	count, err := query.Count[record.PluginRepoGitRef](
		s.ctx, s.cache,
		clause.Eq{Column: "repo_id", Value: s.repoID},
	)
	return int(count), err
}

func (s *sqliteGitStorer) PackRefs() error {
	return nil
}

func (s *sqliteGitStorer) SetShallow(hashes []plumbing.Hash) error {
	if _, err := query.Delete[record.PluginRepoGitShallow](
		s.ctx, s.cache,
		clause.Eq{Column: "repo_id", Value: s.repoID},
	); err != nil {
		return err
	}
	if len(hashes) == 0 {
		return nil
	}
	rows := make([]record.PluginRepoGitShallow, 0, len(hashes))
	for _, h := range hashes {
		rows = append(rows, record.PluginRepoGitShallow{RepoID: s.repoID, Hash: h.String()})
	}
	return query.CreateInBatches(s.ctx, s.cache, &rows, 100)
}

func (s *sqliteGitStorer) Shallow() ([]plumbing.Hash, error) {
	rows, err := query.Find[record.PluginRepoGitShallow](
		s.ctx, s.cache,
		clause.Eq{Column: "repo_id", Value: s.repoID},
	)
	if err != nil {
		return nil, err
	}
	hashes := make([]plumbing.Hash, 0, len(rows))
	for _, row := range rows {
		hashes = append(hashes, plumbing.NewHash(row.Hash))
	}
	return hashes, nil
}

func (s *sqliteGitStorer) SetIndex(idx *index.Index) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.idx = idx
	return nil
}

func (s *sqliteGitStorer) Index() (*index.Index, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idx == nil {
		return &index.Index{Version: 2}, nil
	}
	return s.idx, nil
}

func (s *sqliteGitStorer) Config() (*config.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil {
		s.cfg = config.NewConfig()
	}
	return s.cfg, nil
}

func (s *sqliteGitStorer) SetConfig(cfg *config.Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	return nil
}

func (s *sqliteGitStorer) Module(name string) (storage.Storer, error) {
	return nil, errors.New("submodules are not supported")
}

func (s *sqliteGitStorer) AddAlternate(remote string) error {
	return nil
}
