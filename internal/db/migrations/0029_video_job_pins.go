// Video job pins owns migration version 8 of the cache file.
//
// Version 8 adds network_id, node_id and share_id to video_jobs: the peer
// offer that runs a job, empty for jobs the router runs itself. It also
// drops cache rows of the removed "network:<slug>" providers: their model
// lists, model imports and video jobs.
package migrations

import (
	"context"
	"fmt"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type cacheVideoJobPin struct {
	ID        string `gorm:"primaryKey"`
	NetworkID string `gorm:"not null;default:''"`
	NodeID    string `gorm:"not null;default:''"`
	ShareID   string `gorm:"not null;default:''"`
}

// TableName pins the video jobs table name.
func (cacheVideoJobPin) TableName() string {
	return "video_jobs"
}

// Cache rows that name a provider. Children go before their parents.
type cacheNetworkModelCapability struct{ ProviderID string }
type cacheNetworkModelModality struct{ ProviderID string }
type cacheNetworkModelEndpoint struct{ ProviderID string }
type cacheNetworkModelInfo struct{ ProviderID string }
type cacheNetworkModelSnapshot struct{ ProviderID string }
type cacheNetworkModelImport struct{ ProviderID string }
type cacheNetworkVideoJob struct{ ProviderID string }

// TableName pins the model info capabilities table name.
func (cacheNetworkModelCapability) TableName() string { return "model_info_capabilities" }

// TableName pins the model info modalities table name.
func (cacheNetworkModelModality) TableName() string { return "model_info_modalities" }

// TableName pins the model info endpoints table name.
func (cacheNetworkModelEndpoint) TableName() string { return "model_info_endpoints" }

// TableName pins the model infos table name.
func (cacheNetworkModelInfo) TableName() string { return "model_infos" }

// TableName pins the model info snapshots table name.
func (cacheNetworkModelSnapshot) TableName() string { return "model_info_snapshots" }

// TableName pins the model imports table name.
func (cacheNetworkModelImport) TableName() string { return "model_imports" }

// TableName pins the video jobs table name.
func (cacheNetworkVideoJob) TableName() string { return "video_jobs" }

func upCacheVideoJobPins(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	for _, column := range []string{"network_id", "node_id", "share_id"} {
		if migrator.HasColumn(&cacheVideoJobPin{}, column) {
			continue
		}
		if err := migrator.AddColumn(&cacheVideoJobPin{}, column); err != nil {
			return fmt.Errorf("add video_jobs.%s: %w", column, err)
		}
	}
	ctx := context.Background()
	removed := clause.Like{Column: clause.Column{Name: "provider_id"}, Value: pooledNetworkPrefix + "%"}
	deletes := []func() (int64, error){
		func() (int64, error) { return query.Delete[cacheNetworkModelCapability](ctx, transaction, removed) },
		func() (int64, error) { return query.Delete[cacheNetworkModelModality](ctx, transaction, removed) },
		func() (int64, error) { return query.Delete[cacheNetworkModelEndpoint](ctx, transaction, removed) },
		func() (int64, error) { return query.Delete[cacheNetworkModelInfo](ctx, transaction, removed) },
		func() (int64, error) { return query.Delete[cacheNetworkModelSnapshot](ctx, transaction, removed) },
		func() (int64, error) { return query.Delete[cacheNetworkModelImport](ctx, transaction, removed) },
		func() (int64, error) { return query.Delete[cacheNetworkVideoJob](ctx, transaction, removed) },
	}
	for _, remove := range deletes {
		if _, err := remove(); err != nil {
			return fmt.Errorf("drop cache rows of network providers: %w", err)
		}
	}
	return nil
}
