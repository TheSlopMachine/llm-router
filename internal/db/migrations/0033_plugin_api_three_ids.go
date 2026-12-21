// Plugin API 3 ids own migration version 25 of the durable database.
//
// Plugin API 3 ids are lowercase: each part matches ^[a-z0-9][a-z0-9-]{0,63}$.
// Version 25 rewrites the ids of installed 2.x plugins into that form, so a
// 3.0 store version with the matching id replaces the plugin in place: its
// storage stays and its data migrations run. The move replays rows as
// version 6 does, because the schema has no ON UPDATE CASCADE. A rewritten
// id that another plugin already holds keeps the old row unchanged.
package migrations

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type pluginThreeIDSnapshot struct {
	ID                 string         `gorm:"primaryKey"`
	DisplayName        string         `gorm:"not null"`
	Author             string         `gorm:"not null"`
	Version            string         `gorm:"not null"`
	PluginAPIVersion   string         `gorm:"not null"`
	Description        string         `gorm:"not null"`
	License            string         `gorm:"not null"`
	Unsafe             bool           `gorm:"not null"`
	Disabled           bool           `gorm:"not null"`
	OriginRepositoryID *string        `gorm:""`
	OriginPath         string         `gorm:"not null"`
	OriginCommit       string         `gorm:"not null;default:''"`
	OriginManual       bool           `gorm:"not null"`
	Declarations       map[string]any `gorm:"serializer:json"`
	Source             []byte         `gorm:"not null"`
	InstalledAt        time.Time      `gorm:"not null"`
	UpdatedAt          time.Time      `gorm:"not null"`
}

// TableName pins the plugins table name.
func (pluginThreeIDSnapshot) TableName() string {
	return "plugins"
}

type pluginOutboxThreeIDSnapshot struct {
	ID       string `gorm:"primaryKey"`
	PluginID string `gorm:"not null;index"`
}

// TableName pins the plugin hook outbox table name.
func (pluginOutboxThreeIDSnapshot) TableName() string {
	return "plugin_hook_outbox"
}

// pluginThreeIDPart lowercases one id part and folds every character
// outside [a-z0-9-] into a single dash.
func pluginThreeIDPart(value string) string {
	var builder strings.Builder
	dash := false
	for _, character := range strings.ToLower(strings.TrimSpace(value)) {
		if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') {
			builder.WriteRune(character)
			dash = false
			continue
		}
		if !dash {
			builder.WriteRune('-')
			dash = true
		}
	}
	part := strings.Trim(builder.String(), "-")
	if len(part) > 64 {
		part = strings.TrimRight(part[:64], "-")
	}
	return part
}

// pluginThreeID rewrites an id into the Plugin API 3 form. An empty result
// means the id cannot be rewritten.
func pluginThreeID(id string) string {
	owner, name, found := strings.Cut(id, "/")
	if !found {
		return ""
	}
	owner, name = pluginThreeIDPart(owner), pluginThreeIDPart(name)
	if owner == "" || name == "" {
		return ""
	}
	return owner + "/" + name
}

func upPluginAPIThreeIDs(transaction *gorm.DB) error {
	ctx := context.Background()
	plugins, err := query.Find[pluginThreeIDSnapshot](ctx, transaction)
	if err != nil {
		return fmt.Errorf("load plugins: %w", err)
	}
	taken := map[string]bool{}
	for _, plugin := range plugins {
		taken[plugin.ID] = true
	}
	for _, plugin := range plugins {
		newID := pluginThreeID(plugin.ID)
		if newID == "" || newID == plugin.ID || taken[newID] {
			continue
		}
		oldID := plugin.ID
		copied := plugin
		copied.ID = newID
		copied.Author, _, _ = strings.Cut(newID, "/")
		if err := query.Create(ctx, transaction, &copied); err != nil {
			return fmt.Errorf("copy plugin %q to %q: %w", oldID, newID, err)
		}
		if err := movePluginChildRows(ctx, transaction, oldID, newID, "plugin_allow_hosts", func(row *pluginAllowHostIdentitySnapshot) { row.PluginID = newID }); err != nil {
			return err
		}
		if err := movePluginChildRows(ctx, transaction, oldID, newID, "plugin_storage", func(row *pluginStorageIdentitySnapshot) { row.PluginID = newID }); err != nil {
			return err
		}
		if err := movePluginChildRows(ctx, transaction, oldID, newID, "plugin_hook_outbox", func(row *pluginOutboxThreeIDSnapshot) { row.PluginID = newID }); err != nil {
			return err
		}
		if _, err := query.Delete[pluginThreeIDSnapshot](ctx, transaction, clause.Eq{Column: "id", Value: oldID}); err != nil {
			return fmt.Errorf("delete plugin %q: %w", oldID, err)
		}
		taken[newID] = true
	}
	return nil
}
