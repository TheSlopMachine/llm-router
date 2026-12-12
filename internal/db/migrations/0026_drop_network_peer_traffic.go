// Drop network peer traffic owns migration version 6 of the cache file.
//
// Version 6 drops network_peer_traffic. The Network page no longer shows
// per-member traffic, and nothing else read the hourly counts.
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

func upCacheDropNetworkPeerTraffic(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if !migrator.HasTable("network_peer_traffic") {
		return nil
	}
	if err := migrator.DropTable("network_peer_traffic"); err != nil {
		return fmt.Errorf("drop network_peer_traffic: %w", err)
	}
	return nil
}
