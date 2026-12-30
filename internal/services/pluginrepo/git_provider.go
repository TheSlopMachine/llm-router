package pluginrepo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/netguard/httpclient"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	gitclient "github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	maxGitIndexBytes = 64 << 10
	maxGitDocBytes   = 256 << 10
	maxGitBlobBytes  = 1 << 20
)

type gitHTTPClientKey struct{}

var (
	gitHTTPTransportOnce sync.Once
	defaultGitHTTPClient = httpclient.NewStreamingWithIPv6(gitHeaderTimeout, nil)
)

type gitContextRoundTripper struct{}

func gitHTTPClientFromContext(ctx context.Context) *http.Client {
	if ctx != nil {
		if client, ok := ctx.Value(gitHTTPClientKey{}).(*http.Client); ok && client != nil {
			return client
		}
	}
	return defaultGitHTTPClient
}

func (gitContextRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	client := gitHTTPClientFromContext(request.Context())
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	return transport.RoundTrip(request)
}

func gitContextCheckRedirect(request *http.Request, via []*http.Request) error {
	client := gitHTTPClientFromContext(request.Context())
	if client.CheckRedirect != nil {
		return client.CheckRedirect(request, via)
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

func installGitHTTPTransport() {
	gitHTTPTransportOnce.Do(func() {
		transport := githttp.NewClient(&http.Client{
			Transport:     gitContextRoundTripper{},
			CheckRedirect: gitContextCheckRedirect,
		})
		gitclient.InstallProtocol("http", transport)
		gitclient.InstallProtocol("https", transport)
	})
}

func withGitHTTPClient(ctx context.Context, client *http.Client) context.Context {
	installGitHTTPTransport()
	if client == nil {
		client = defaultGitHTTPClient
	}
	return context.WithValue(ctx, gitHTTPClientKey{}, client)
}

func isNetworkTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

type gitSyncResult struct {
	HeadCommit    string
	DefaultBranch string
	Index         *repositoryIndex
	IndexJSON     []byte
	IndexDir      string
	Readme        string
	License       string
	Storer        *sqliteGitStorer
	Versions      []record.PluginRepoVersion
}

// DescribeFunc resolves plugin subsystems and icon without installing.
// Libraries are the shared libraries of the same repository version.
type DescribeFunc func(ctx context.Context, source []byte, libraries []luaplugin.Library) (luaplugin.Description, error)

// treeLibraries reads the shared libraries of one commit.
func treeLibraries(tree *object.Tree, repositoryTitle string) []luaplugin.Library {
	libraries := []luaplugin.Library{}
	directory, err := tree.Tree(strings.TrimSuffix(libraryDirectory, "/"))
	if err != nil {
		return libraries
	}
	for _, entry := range directory.Entries {
		if !entry.Mode.IsFile() || !strings.HasSuffix(entry.Name, ".lua") {
			continue
		}
		file, err := directory.TreeEntryFile(&entry)
		if err != nil || file.Size > maxGitBlobBytes {
			continue
		}
		contents, err := file.Contents()
		if err != nil {
			continue
		}
		libraries = append(libraries, luaplugin.Library{Source: []byte(contents), Origin: repositoryTitle + ": " + libraryDirectory + entry.Name})
	}
	return libraries
}

func syncGitRepository(
	ctx context.Context,
	cache *gorm.DB,
	repoRecord *RepoRecord,
	previousHead string,
	httpClient *http.Client,
	describer DescribeFunc,
	logger *slog.Logger,
) (*gitSyncResult, error) {
	gitCtx := withGitHTTPClient(ctx, httpClient)
	storer := newBufferedSQLiteGitStorer(gitCtx, cache, repoRecord.ID)
	repo, err := git.Open(storer, nil)
	if err != nil {
		if !errors.Is(err, git.ErrRepositoryNotExists) {
			return nil, fmt.Errorf("open cached git repository: %w", err)
		}
		repo, err = cloneGitRepository(gitCtx, storer, repoRecord.SourceURL)
		if err != nil {
			return nil, err
		}
	} else {
		if err := fetchGitRepository(gitCtx, storer, repo, repoRecord.SourceURL); err != nil {
			return nil, err
		}
	}

	headRef, err := repo.Head()
	if err != nil {
		return nil, fmt.Errorf("resolve git head: %w", err)
	}
	headHash := headRef.Hash()
	defaultBranch := strings.TrimPrefix(headRef.Name().String(), "refs/heads/")

	headCommit, err := repo.CommitObject(headHash)
	if err != nil {
		return nil, fmt.Errorf("read head commit %s: %w", headHash.String(), err)
	}
	headTree, err := headCommit.Tree()
	if err != nil {
		return nil, fmt.Errorf("read head tree %s: %w", headHash.String(), err)
	}

	indexDir, indexBytes, indexDoc, err := readGitIndex(headTree)
	if err != nil {
		return nil, err
	}

	readme := readGitDocCandidates(headTree, indexDir, []string{"README.md"})
	license := readGitDocCandidates(headTree, indexDir, []string{"LICENSE.md", "LICENSE", "LICENSE.txt"})

	paths := resolveGitPluginPaths(indexDoc, indexDir)
	versions, err := collectGitVersions(gitCtx, cache, repo, repoRecord.ID, headHash, previousHead, paths, describer, logger)
	if err != nil {
		return nil, fmt.Errorf("index git plugin versions: %w", err)
	}

	return &gitSyncResult{
		HeadCommit:    headHash.String(),
		DefaultBranch: defaultBranch,
		Index:         indexDoc,
		IndexJSON:     indexBytes,
		IndexDir:      indexDir,
		Readme:        readme,
		License:       license,
		Storer:        storer,
		Versions:      versions,
	}, nil
}

func cloneGitRepository(ctx context.Context, storer *sqliteGitStorer, sourceURL string) (*git.Repository, error) {
	candidates := []string{sourceURL}
	if !strings.HasSuffix(strings.ToLower(sourceURL), ".git") {
		candidates = append(candidates, sourceURL+".git")
	}
	var lastErr error
	for _, candidate := range candidates {
		repo, err := git.CloneContext(ctx, storer, nil, &git.CloneOptions{
			URL:          candidate,
			SingleBranch: true,
			Tags:         git.NoTags,
		})
		if err == nil {
			return repo, nil
		}
		lastErr = err
		if ctx.Err() != nil || isNetworkTimeout(err) {
			return nil, fmt.Errorf("git clone %q: %w", sourceURL, err)
		}
	}
	return nil, fmt.Errorf("git clone %q: %w", sourceURL, lastErr)
}

func fetchGitRepository(ctx context.Context, storer *sqliteGitStorer, repo *git.Repository, sourceURL string) error {
	if _, err := repo.Remote("origin"); errors.Is(err, git.ErrRemoteNotFound) {
		if _, err := repo.CreateRemote(&config.RemoteConfig{
			Name: "origin",
			URLs: []string{sourceURL},
		}); err != nil {
			return fmt.Errorf("create origin remote: %w", err)
		}
	}
	err := repo.FetchContext(ctx, &git.FetchOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{"+refs/heads/*:refs/remotes/origin/*"},
		Force:      true,
		Tags:       git.NoTags,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return fmt.Errorf("git fetch: %w", err)
	}
	symRef, err := storer.Reference(plumbing.HEAD)
	if err != nil || symRef.Type() != plumbing.SymbolicReference {
		return nil
	}
	branchName := strings.TrimPrefix(symRef.Target().String(), "refs/heads/")
	remoteRef, err := storer.Reference(plumbing.NewRemoteReferenceName("origin", branchName))
	if err != nil {
		return nil
	}
	return storer.SetReference(plumbing.NewHashReference(symRef.Target(), remoteRef.Hash()))
}

func readGitIndex(tree *object.Tree) (string, []byte, *repositoryIndex, error) {
	candidates := []struct {
		dir  string
		path string
	}{
		{dir: "llm-router-plugins", path: "llm-router-plugins/index.json"},
		{dir: "", path: "index.json"},
	}
	for _, candidate := range candidates {
		file, err := tree.File(candidate.path)
		if err != nil {
			continue
		}
		data, err := readGitFileBytes(file, maxGitIndexBytes)
		if err != nil {
			return "", nil, nil, fmt.Errorf("read %s: %w", candidate.path, err)
		}
		var index repositoryIndex
		if err := json.Unmarshal(data, &index); err != nil {
			return "", nil, nil, fmt.Errorf("decode %s: %w", candidate.path, err)
		}
		if len(index.Plugins) == 0 {
			return "", nil, nil, fmt.Errorf("%s lists no plugins", candidate.path)
		}
		return candidate.dir, data, &index, nil
	}
	return "", nil, nil, fmt.Errorf("repository does not contain llm-router-plugins/index.json or index.json")
}

func readGitDocCandidates(tree *object.Tree, indexDir string, names []string) string {
	dirs := []string{}
	if indexDir != "" {
		dirs = append(dirs, indexDir)
	}
	dirs = append(dirs, "")
	for _, dir := range dirs {
		for _, name := range names {
			path := name
			if dir != "" {
				path = dir + "/" + name
			}
			file, err := tree.File(path)
			if err != nil {
				continue
			}
			data, err := readGitFileBytes(file, maxGitDocBytes)
			if err == nil {
				return string(data)
			}
		}
	}
	return ""
}

func readGitFileBytes(file *object.File, limit int64) ([]byte, error) {
	reader, err := file.Reader()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(io.LimitReader(reader, limit))
}

func resolveGitPluginPaths(index *repositoryIndex, indexDir string) []string {
	seen := map[string]bool{}
	paths := make([]string, 0, len(index.Plugins))
	for _, name := range index.Plugins {
		name = strings.TrimSpace(name)
		if name == "" || !strings.HasSuffix(name, ".lua") || strings.Contains(name, "/") {
			continue
		}
		fullPath := name
		if indexDir != "" {
			fullPath = indexDir + "/" + name
		}
		if seen[fullPath] {
			continue
		}
		seen[fullPath] = true
		paths = append(paths, fullPath)
	}
	sort.Strings(paths)
	return paths
}

func collectGitVersions(
	ctx context.Context,
	cache *gorm.DB,
	repo *git.Repository,
	repoID string,
	headHash plumbing.Hash,
	previousHead string,
	paths []string,
	describer DescribeFunc,
	logger *slog.Logger,
) ([]record.PluginRepoVersion, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	// If any plugin path has never been indexed, walk full history so newly
	// added index entries get their commit history too.
	stopAt := previousHead
	if stopAt != "" {
		for _, p := range paths {
			count, err := query.Count[record.PluginRepoVersion](
				ctx, cache,
				clause.Eq{Column: "repo_id", Value: repoID},
				clause.Eq{Column: "path", Value: p},
			)
			if err != nil || count == 0 {
				stopAt = ""
				break
			}
		}
	}
	if stopAt == headHash.String() {
		return nil, nil
	}

	iter, err := repo.Log(&git.LogOptions{
		From:  headHash,
		Order: git.LogOrderCommitterTime,
	})
	if err != nil {
		return nil, err
	}
	defer iter.Close()

	versions := []record.PluginRepoVersion{}
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		commit, err := iter.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		commitSHA := commit.Hash.String()
		if stopAt != "" && commitSHA == stopAt {
			break
		}
		tree, err := commit.Tree()
		if err != nil {
			continue
		}
		var parentTree *object.Tree
		// libraries load once per commit, only when a plugin changed in it.
		var libraries []luaplugin.Library
		if commit.NumParents() > 0 {
			if parent, err := commit.Parent(0); err == nil {
				parentTree, _ = parent.Tree()
			}
		}

		for _, path := range paths {
			entry, err := tree.FindEntry(path)
			if err != nil {
				continue
			}
			if parentTree != nil {
				if parentEntry, err := parentTree.FindEntry(path); err == nil && parentEntry.Hash == entry.Hash {
					continue
				}
			}
			if libraries == nil {
				libraries = treeLibraries(tree, repoID)
			}
			versionRow := buildPluginVersionRow(ctx, repo, repoID, path, commit, entry.Hash, libraries, describer, logger)
			versions = append(versions, versionRow)
		}
	}
	return versions, nil
}

func buildPluginVersionRow(
	ctx context.Context,
	repo *git.Repository,
	repoID string,
	path string,
	commit *object.Commit,
	blobHash plumbing.Hash,
	libraries []luaplugin.Library,
	describer DescribeFunc,
	logger *slog.Logger,
) record.PluginRepoVersion {
	firstLine := strings.TrimSpace(strings.SplitN(commit.Message, "\n", 2)[0])
	row := record.PluginRepoVersion{
		RepoID:        repoID,
		Path:          path,
		CommitHash:    commit.Hash.String(),
		BlobHash:      blobHash.String(),
		CommittedAt:   commit.Committer.When.UTC(),
		CommitMessage: firstLine,
	}
	blob, err := repo.BlobObject(blobHash)
	if err != nil {
		row.ParseError = err.Error()
		return row
	}
	reader, err := blob.Reader()
	if err != nil {
		row.ParseError = err.Error()
		return row
	}
	defer reader.Close()
	source, err := io.ReadAll(io.LimitReader(reader, maxGitBlobBytes))
	if err != nil {
		row.ParseError = err.Error()
		return row
	}

	manifest, err := luaplugin.ParseManifest(source)
	if err != nil {
		row.ParseError = "manifest: " + err.Error()
		return row
	}
	row.PluginID = manifest.ID
	row.Version = manifest.Version
	row.PluginAPIVersion = manifest.API
	row.DisplayName = manifest.Name
	row.Author = manifest.Author()
	row.Description = manifest.Description

	if rawPerms, err := json.Marshal(manifest.Permissions(manifest.Libraries)); err == nil {
		row.PermissionsJSON = rawPerms
	}

	compatibility := luaplugin.Compatibility(manifest.API)
	subsystems := []string{}
	if compatibility.Compatible && describer != nil {
		if desc, err := describer(ctx, source, libraries); err == nil {
			if desc.Subsystems != nil {
				subsystems = desc.Subsystems
			}
			row.IconURL = desc.Icon
		} else if logger != nil {
			logger.Debug("Plugin description fails", "repository_id", repoID, "path", path, "commit", row.CommitHash, "error", err)
		}
	}
	if rawSubs, err := json.Marshal(subsystems); err == nil {
		row.SubsystemsJSON = rawSubs
	}
	return row
}

func readGitBlob(ctx context.Context, cache *gorm.DB, repoID, path, commitHash string) ([]byte, error) {
	storer := newSQLiteGitStorer(ctx, cache, repoID)
	repo, err := git.Open(storer, nil)
	if err != nil {
		return nil, fmt.Errorf("open cached git repository %q: %w", repoID, err)
	}
	var targetHash plumbing.Hash
	if commitHash == "" {
		headRef, err := repo.Head()
		if err != nil {
			return nil, fmt.Errorf("resolve git head: %w", err)
		}
		targetHash = headRef.Hash()
	} else {
		targetHash = plumbing.NewHash(commitHash)
	}
	commit, err := repo.CommitObject(targetHash)
	if err != nil {
		return nil, fmt.Errorf("commit %q not found: %w", targetHash.String(), err)
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, fmt.Errorf("tree for commit %q: %w", targetHash.String(), err)
	}
	file, err := tree.File(path)
	if err != nil {
		return nil, fmt.Errorf("plugin %q not found at commit %s", path, targetHash.String())
	}
	return readGitFileBytes(file, maxGitBlobBytes)
}

// readGitTreeLibraries reads the shared libraries present in a cached Git
// commit tree so older compatible plugin commits keep resolving their
// dependencies even after HEAD moves to a newer plugin API.
func readGitTreeLibraries(ctx context.Context, cache *gorm.DB, repoID, commitHash, repositoryTitle string) ([]luaplugin.Library, error) {
	storer := newSQLiteGitStorer(ctx, cache, repoID)
	repo, err := git.Open(storer, nil)
	if err != nil {
		return nil, fmt.Errorf("open cached git repository %q: %w", repoID, err)
	}
	var targetHash plumbing.Hash
	if commitHash == "" {
		headRef, err := repo.Head()
		if err != nil {
			return nil, fmt.Errorf("resolve git head: %w", err)
		}
		targetHash = headRef.Hash()
	} else {
		targetHash = plumbing.NewHash(commitHash)
	}
	commit, err := repo.CommitObject(targetHash)
	if err != nil {
		return nil, fmt.Errorf("commit %q not found: %w", targetHash.String(), err)
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, fmt.Errorf("tree for commit %q: %w", targetHash.String(), err)
	}
	return treeLibraries(tree, repositoryTitle), nil
}

// reindexCachedGitRepository re-parses every cached commit under the current
// router plugin API without touching the network.
func reindexCachedGitRepository(
	ctx context.Context,
	cache *gorm.DB,
	repoRecord *RepoRecord,
	describer DescribeFunc,
	logger *slog.Logger,
) ([]record.PluginRepoVersion, error) {
	storer := newSQLiteGitStorer(ctx, cache, repoRecord.ID)
	repo, err := git.Open(storer, nil)
	if err != nil {
		return nil, fmt.Errorf("open cached git repository: %w", err)
	}
	headRef, err := repo.Head()
	if err != nil {
		return nil, fmt.Errorf("resolve git head: %w", err)
	}
	headHash := headRef.Hash()
	headCommit, err := repo.CommitObject(headHash)
	if err != nil {
		return nil, fmt.Errorf("read head commit %s: %w", headHash.String(), err)
	}
	headTree, err := headCommit.Tree()
	if err != nil {
		return nil, fmt.Errorf("read head tree %s: %w", headHash.String(), err)
	}
	indexDir, _, indexDoc, err := readGitIndex(headTree)
	if err != nil {
		return nil, err
	}
	paths := resolveGitPluginPaths(indexDoc, indexDir)
	return collectGitVersions(ctx, cache, repo, repoRecord.ID, headHash, "", paths, describer, logger)
}
