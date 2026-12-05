// Virtual auto sort owns migration version 18 of the durable database.
//
// Version 18 adds virtual_models.auto_sort: the switch that orders a virtual
// model's members by the model ranking. Existing rows get false, so a member
// order set by hand stays.
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

type virtualModelAutoSortSnapshot struct {
	AutoSort bool `gorm:"column:auto_sort;not null;default:false"`
}

// TableName pins the virtual models table name.
func (virtualModelAutoSortSnapshot) TableName() string {
	return "virtual_models"
}

func upVirtualAutoSort(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if migrator.HasColumn(&virtualModelAutoSortSnapshot{}, "auto_sort") {
		return nil
	}
	if err := migrator.AddColumn(&virtualModelAutoSortSnapshot{}, "AutoSort"); err != nil {
		return fmt.Errorf("add virtual_models.auto_sort: %w", err)
	}
	return nil
}
