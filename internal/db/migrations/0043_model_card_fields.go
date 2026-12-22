// Model card fields own migration version 19 of the cache file.
//
// Version 19 adds the card fields model_infos did not keep: the rank anchor,
// the list prices, the meter group and the number of credentials that list
// the model. Stored lists fill them on their next refresh.
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

type cacheModelInfoCardFields struct {
	ProviderID      string `gorm:"primaryKey"`
	ModelName       string `gorm:"primaryKey"`
	RankAnchor      []byte `gorm:""`
	Pricing         []byte `gorm:""`
	MeterGroup      string `gorm:"not null;default:''"`
	CredentialCount int    `gorm:"not null;default:0"`
}

// TableName pins the model infos table name.
func (cacheModelInfoCardFields) TableName() string {
	return "model_infos"
}

func upCacheModelCardFields(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	for _, column := range []string{"rank_anchor", "pricing", "meter_group", "credential_count"} {
		if migrator.HasColumn(&cacheModelInfoCardFields{}, column) {
			continue
		}
		if err := migrator.AddColumn(&cacheModelInfoCardFields{}, column); err != nil {
			return fmt.Errorf("add model_infos.%s: %w", column, err)
		}
	}
	return nil
}
