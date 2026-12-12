// Drop cluster node owns migration version 21 of the durable database.
//
// Version 21 drops instance_settings.is_cluster_node. Nothing ever read the
// flag; router networks replace it with memberships in the networks table.
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

type instanceClusterNodeSnapshot struct {
	ID            int64 `gorm:"primaryKey"`
	IsClusterNode bool  `gorm:"column:is_cluster_node"`
}

// TableName pins the instance settings table name.
func (instanceClusterNodeSnapshot) TableName() string {
	return "instance_settings"
}

func upDropClusterNode(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if !migrator.HasColumn(&instanceClusterNodeSnapshot{}, "is_cluster_node") {
		return nil
	}
	if err := migrator.DropColumn(&instanceClusterNodeSnapshot{}, "is_cluster_node"); err != nil {
		return fmt.Errorf("drop instance_settings.is_cluster_node: %w", err)
	}
	return nil
}
