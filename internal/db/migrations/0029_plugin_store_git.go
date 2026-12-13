// Plugin store git owns migration version 23 of the durable database.
//
// Version 23 drops the unique constraint on plugin_repositories.index_url so
// multiple Git repositories (which carry an empty index_url) can coexist, adds
// plugins.origin_commit for pinning/rolling back to a specific Git commit, and
// migrates the built-in official store repository from its legacy raw index URL
// to the Git repository URL.
package migrations

import (
	"context"
	"fmt"
	"hash/fnv"
	"strconv"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	officialStoreGitURL       = "https://github.com/TheSlopMachine/llm-router-store"
	officialStoreGitBuiltinID = "git/https-github-com-theslopmachine-llm-router-store-"
)

type pluginRepositoryV23 struct {
	ID          string    `gorm:"primaryKey"`
	Kind        string    `gorm:"not null"`
	IndexURL    string    `gorm:"not null"`
	SourceURL   string    `gorm:"not null"`
	Title       string    `gorm:"not null"`
	Description string    `gorm:"not null"`
	Builtin     bool      `gorm:"not null"`
	AddedAt     time.Time `gorm:"not null"`
}

// TableName pins the plugin_repositories table name.
func (pluginRepositoryV23) TableName() string {
	return "plugin_repositories"
}

type pluginOriginCommitSnapshot struct {
	ID                 string  `gorm:"primaryKey"`
	OriginRepositoryID *string `gorm:""`
	OriginCommit       string  `gorm:"not null;default:''"`
}

// TableName pins the plugins table name.
func (pluginOriginCommitSnapshot) TableName() string {
	return "plugins"
}

func officialGitRepoID() string {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(officialStoreGitURL))
	return officialStoreGitBuiltinID + strconv.FormatUint(uint64(sum.Sum32()), 16)
}

func upPluginStoreGit(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if migrator.HasIndex(&pluginRepositoryV23{}, "idx_plugin_repositories_index_url") {
		if err := migrator.DropIndex(&pluginRepositoryV23{}, "idx_plugin_repositories_index_url"); err != nil {
			return fmt.Errorf("drop plugin_repositories index_url unique index: %w", err)
		}
	}
	if !migrator.HasColumn(&pluginOriginCommitSnapshot{}, "OriginCommit") {
		if err := migrator.AddColumn(&pluginOriginCommitSnapshot{}, "OriginCommit"); err != nil {
			return fmt.Errorf("add plugins.origin_commit: %w", err)
		}
	}
	ctx := context.Background()
	rows, err := query.Find[pluginRepositoryV23](ctx, transaction, clause.Eq{Column: "builtin", Value: true})
	if err != nil {
		return fmt.Errorf("read builtin plugin repositories: %w", err)
	}
	targetID := officialGitRepoID()
	for _, row := range rows {
		if row.Kind != "index" || row.SourceURL != officialStoreGitURL {
			continue
		}
		if row.ID == targetID {
			continue
		}
		existingTargets, err := query.Find[pluginRepositoryV23](ctx, transaction, clause.Eq{Column: "id", Value: targetID})
		if err != nil {
			return fmt.Errorf("check target builtin repository: %w", err)
		}
		if len(existingTargets) == 0 {
			upgraded := pluginRepositoryV23{
				ID:          targetID,
				Kind:        "git",
				IndexURL:    "",
				SourceURL:   officialStoreGitURL,
				Title:       row.Title,
				Description: row.Description,
				Builtin:     true,
				AddedAt:     row.AddedAt,
			}
			if err := query.Create(ctx, transaction, &upgraded); err != nil {
				return fmt.Errorf("create git builtin repository: %w", err)
			}
		}
		if _, err := query.Update[pluginOriginCommitSnapshot](
			ctx, transaction, "origin_repository_id", targetID,
			clause.Eq{Column: "origin_repository_id", Value: row.ID},
		); err != nil {
			return fmt.Errorf("repoint plugins from legacy builtin repository: %w", err)
		}
		if _, err := query.Delete[pluginRepositoryV23](ctx, transaction, clause.Eq{Column: "id", Value: row.ID}); err != nil {
			return fmt.Errorf("delete legacy builtin repository: %w", err)
		}
	}
	return nil
}
