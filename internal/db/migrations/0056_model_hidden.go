// Model hidden owns migration version 37 of the durable database.
//
// Version 37 adds hidden columns to model_overrides and virtual_models so
// models can be omitted from API listings while remaining routable. Existing
// rows default to false.
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

type modelOverrideHiddenSnapshot struct {
	Hidden bool `gorm:"column:hidden;not null;default:false"`
}

// TableName pins the model overrides table name.
func (modelOverrideHiddenSnapshot) TableName() string {
	return "model_overrides"
}

type virtualModelHiddenSnapshot struct {
	Hidden bool `gorm:"column:hidden;not null;default:false"`
}

// TableName pins the virtual models table name.
func (virtualModelHiddenSnapshot) TableName() string {
	return "virtual_models"
}

func upModelHidden(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if !migrator.HasColumn(&modelOverrideHiddenSnapshot{}, "hidden") {
		if err := migrator.AddColumn(&modelOverrideHiddenSnapshot{}, "Hidden"); err != nil {
			return fmt.Errorf("add model_overrides.hidden: %w", err)
		}
	}
	if !migrator.HasColumn(&virtualModelHiddenSnapshot{}, "hidden") {
		if err := migrator.AddColumn(&virtualModelHiddenSnapshot{}, "Hidden"); err != nil {
			return fmt.Errorf("add virtual_models.hidden: %w", err)
		}
	}
	return nil
}
