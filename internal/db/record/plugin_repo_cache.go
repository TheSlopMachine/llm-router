package record

import "time"

// PluginRepoSyncState stores the latest sync metadata and cached index/docs
// for one plugin repository in cache.db.
type PluginRepoSyncState struct {
	RepoID           string     `gorm:"primaryKey"`
	HeadCommit       string     `gorm:"not null;default:''"`
	DefaultBranch    string     `gorm:"not null;default:''"`
	IndexedRouterAPI string     `gorm:"not null;default:''"`
	SyncedAt         *time.Time `gorm:""`
	LastError        string     `gorm:"not null;default:''"`
	IndexJSON        []byte     `gorm:""`
	Readme           string     `gorm:"not null;default:''"`
	License          string     `gorm:"not null;default:''"`
}

// TableName pins the plugin_repo_sync_states table name.
func (PluginRepoSyncState) TableName() string {
	return "plugin_repo_sync_states"
}

// PluginRepoGitRef stores one Git reference (branch, tag, or symbolic HEAD)
// for a cached Git plugin repository.
type PluginRepoGitRef struct {
	RepoID string `gorm:"primaryKey"`
	Name   string `gorm:"primaryKey"`
	Target string `gorm:"not null"`
	Kind   string `gorm:"not null"`
}

// TableName pins the plugin_repo_git_refs table name.
func (PluginRepoGitRef) TableName() string {
	return "plugin_repo_git_refs"
}

// PluginRepoGitObject stores one Git encoded object (commit, tree, blob, tag)
// for a cached Git plugin repository.
type PluginRepoGitObject struct {
	RepoID     string `gorm:"primaryKey"`
	Hash       string `gorm:"primaryKey"`
	ObjectType int8   `gorm:"not null"`
	Size       int64  `gorm:"not null"`
	Data       []byte `gorm:"not null"`
}

// TableName pins the plugin_repo_git_objects table name.
func (PluginRepoGitObject) TableName() string {
	return "plugin_repo_git_objects"
}

// PluginRepoGitShallow stores shallow boundary commit hashes for a cached Git
// plugin repository.
type PluginRepoGitShallow struct {
	RepoID string `gorm:"primaryKey"`
	Hash   string `gorm:"primaryKey"`
}

// TableName pins the plugin_repo_git_shallows table name.
func (PluginRepoGitShallow) TableName() string {
	return "plugin_repo_git_shallows"
}

// PluginRepoVersion caches parsed manifest and describe metadata for one
// plugin file at a specific Git commit (or synthetic head for index repos).
type PluginRepoVersion struct {
	RepoID           string    `gorm:"primaryKey"`
	Path             string    `gorm:"primaryKey"`
	CommitHash       string    `gorm:"primaryKey"`
	PluginID         string    `gorm:"not null;default:''"`
	BlobHash         string    `gorm:"not null;default:''"`
	Version          string    `gorm:"not null;default:''"`
	PluginAPIVersion string    `gorm:"not null;default:''"`
	DisplayName      string    `gorm:"not null;default:''"`
	Author           string    `gorm:"not null;default:''"`
	Description      string    `gorm:"not null;default:''"`
	PermissionsJSON  []byte    `gorm:""`
	SubsystemsJSON   []byte    `gorm:""`
	IconURL          string    `gorm:"not null;default:''"`
	CommittedAt      time.Time `gorm:"not null"`
	CommitMessage    string    `gorm:"not null;default:''"`
	ParseError       string    `gorm:"not null;default:''"`
}

// TableName pins the plugin_repo_versions table name.
func (PluginRepoVersion) TableName() string {
	return "plugin_repo_versions"
}

// PluginRepoBlob caches downloaded plugin source bytes for simple URL
// (index) repositories.
type PluginRepoBlob struct {
	RepoID    string    `gorm:"primaryKey"`
	Path      string    `gorm:"primaryKey"`
	Source    []byte    `gorm:"not null"`
	FetchedAt time.Time `gorm:"not null"`
}

// TableName pins the plugin_repo_blobs table name.
func (PluginRepoBlob) TableName() string {
	return "plugin_repo_blobs"
}
