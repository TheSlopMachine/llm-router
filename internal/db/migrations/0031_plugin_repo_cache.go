// Plugin repo cache owns migration version 10 of the cache file.
//
// Version 10 creates tables for caching Git repository objects, refs, sync
// state, parsed plugin version metadata, and simple-URL plugin blobs.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type cachePluginRepoSyncState struct {
	RepoID        string     `gorm:"primaryKey"`
	HeadCommit    string     `gorm:"not null;default:''"`
	DefaultBranch string     `gorm:"not null;default:''"`
	SyncedAt      *time.Time `gorm:""`
	LastError     string     `gorm:"not null;default:''"`
	IndexJSON     []byte     `gorm:""`
	Readme        string     `gorm:"not null;default:''"`
	License       string     `gorm:"not null;default:''"`
}

// TableName pins the plugin_repo_sync_states table name.
func (cachePluginRepoSyncState) TableName() string {
	return "plugin_repo_sync_states"
}

type cachePluginRepoGitRef struct {
	RepoID string `gorm:"primaryKey"`
	Name   string `gorm:"primaryKey"`
	Target string `gorm:"not null"`
	Kind   string `gorm:"not null"`
}

// TableName pins the plugin_repo_git_refs table name.
func (cachePluginRepoGitRef) TableName() string {
	return "plugin_repo_git_refs"
}

type cachePluginRepoGitObject struct {
	RepoID     string `gorm:"primaryKey"`
	Hash       string `gorm:"primaryKey"`
	ObjectType int8   `gorm:"not null"`
	Size       int64  `gorm:"not null"`
	Data       []byte `gorm:"not null"`
}

// TableName pins the plugin_repo_git_objects table name.
func (cachePluginRepoGitObject) TableName() string {
	return "plugin_repo_git_objects"
}

type cachePluginRepoGitShallow struct {
	RepoID string `gorm:"primaryKey"`
	Hash   string `gorm:"primaryKey"`
}

// TableName pins the plugin_repo_git_shallows table name.
func (cachePluginRepoGitShallow) TableName() string {
	return "plugin_repo_git_shallows"
}

type cachePluginRepoVersion struct {
	RepoID           string    `gorm:"primaryKey"`
	Path             string    `gorm:"primaryKey"`
	CommitHash       string    `gorm:"primaryKey"`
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
func (cachePluginRepoVersion) TableName() string {
	return "plugin_repo_versions"
}

type cachePluginRepoBlob struct {
	RepoID    string    `gorm:"primaryKey"`
	Path      string    `gorm:"primaryKey"`
	Source    []byte    `gorm:"not null"`
	FetchedAt time.Time `gorm:"not null"`
}

// TableName pins the plugin_repo_blobs table name.
func (cachePluginRepoBlob) TableName() string {
	return "plugin_repo_blobs"
}

func upCachePluginRepo(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	tables := []struct {
		name  string
		model any
	}{
		{"plugin_repo_sync_states", &cachePluginRepoSyncState{}},
		{"plugin_repo_git_refs", &cachePluginRepoGitRef{}},
		{"plugin_repo_git_objects", &cachePluginRepoGitObject{}},
		{"plugin_repo_git_shallows", &cachePluginRepoGitShallow{}},
		{"plugin_repo_versions", &cachePluginRepoVersion{}},
		{"plugin_repo_blobs", &cachePluginRepoBlob{}},
	}
	for _, table := range tables {
		if !migrator.HasTable(table.model) {
			if err := migrator.CreateTable(table.model); err != nil {
				return fmt.Errorf("create %s: %w", table.name, err)
			}
		}
	}
	return nil
}
