// Calendar settings own migration version 27 of the durable database.
//
// Version 27 adds the router time zone and the first day of the week to the
// instance settings row. An empty zone follows the zone of the host. The
// week start counts from Sunday, as time.Weekday does; the default is Monday.
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

type instanceCalendarSnapshot struct {
	ID        int64  `gorm:"primaryKey;check:id = 1"`
	TimeZone  string `gorm:"not null;default:''"`
	WeekStart int    `gorm:"not null;default:1"`
}

// TableName pins the instance settings table name.
func (instanceCalendarSnapshot) TableName() string {
	return "instance_settings"
}

func upCalendarSettings(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	for _, column := range []string{"time_zone", "week_start"} {
		if migrator.HasColumn(&instanceCalendarSnapshot{}, column) {
			continue
		}
		if err := migrator.AddColumn(&instanceCalendarSnapshot{}, column); err != nil {
			return fmt.Errorf("add instance_settings.%s: %w", column, err)
		}
	}
	return nil
}
