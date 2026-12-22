// Direct IPv6 owns migration version 29 of the durable database.
//
// Version 29 adds the network setting of direct connections to the instance
// settings row. The default keeps them on IPv4, as before.
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

type instanceDirectIPv6Snapshot struct {
	ID         int64 `gorm:"primaryKey;check:id = 1"`
	DirectIPv6 bool  `gorm:"column:direct_ipv6;not null;default:false"`
}

// TableName pins the instance settings table name.
func (instanceDirectIPv6Snapshot) TableName() string {
	return "instance_settings"
}

func upDirectIPv6(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if migrator.HasColumn(&instanceDirectIPv6Snapshot{}, "direct_ipv6") {
		return nil
	}
	if err := migrator.AddColumn(&instanceDirectIPv6Snapshot{}, "direct_ipv6"); err != nil {
		return fmt.Errorf("add instance_settings.direct_ipv6: %w", err)
	}
	return nil
}
