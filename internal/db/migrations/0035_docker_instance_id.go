// Docker instance ids own migration version 26 of the durable database.
//
// Routers that share one Docker host default to the same namespace, so the
// namespace alone cannot tell their objects apart: the orphan sweep of one
// router removed the containers and volumes of another. Version 26 gives
// each router a random instance id that labels the objects it creates; the
// sweep removes only objects that carry it.
package migrations

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type dockerInstanceSnapshot struct {
	ID         int64  `gorm:"primaryKey"`
	InstanceID string `gorm:"not null;default:''"`
}

// TableName pins the docker connections table name.
func (dockerInstanceSnapshot) TableName() string {
	return "docker_connections"
}

func upDockerInstanceID(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if !migrator.HasColumn(&dockerInstanceSnapshot{}, "InstanceID") {
		if err := migrator.AddColumn(&dockerInstanceSnapshot{}, "InstanceID"); err != nil {
			return fmt.Errorf("add docker connections instance_id: %w", err)
		}
	}
	if _, err := query.Update[dockerInstanceSnapshot](context.Background(), transaction, "instance_id", strings.ToLower(rand.Text()), clause.Eq{Column: "instance_id", Value: ""}); err != nil {
		return fmt.Errorf("set docker instance id: %w", err)
	}
	return nil
}
