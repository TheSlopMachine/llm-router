// Network cache owns migration version 5 of the cache file.
//
// Version 5 creates network_node_states (the last signed state of each
// member, so a restarted router knows where to dial) and
// network_peer_traffic (hourly request counts exchanged with each peer).
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type cacheNetworkNodeState struct {
	NetworkID string `gorm:"primaryKey"`
	NodeID    string `gorm:"primaryKey"`
	Body      []byte `gorm:"not null"`
	Signature []byte `gorm:"not null"`
}

// TableName pins the network node states table name.
func (cacheNetworkNodeState) TableName() string {
	return "network_node_states"
}

type cacheNetworkPeerTraffic struct {
	NetworkID string    `gorm:"primaryKey"`
	NodeID    string    `gorm:"primaryKey"`
	Hour      time.Time `gorm:"primaryKey;index"`
	Served    int64     `gorm:"not null"`
	Sent      int64     `gorm:"not null"`
	Failed    int64     `gorm:"not null"`
}

// TableName pins the network peer traffic table name.
func (cacheNetworkPeerTraffic) TableName() string {
	return "network_peer_traffic"
}

func upCacheNetwork(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if !migrator.HasTable(&cacheNetworkNodeState{}) {
		if err := migrator.CreateTable(&cacheNetworkNodeState{}); err != nil {
			return fmt.Errorf("create network_node_states: %w", err)
		}
	}
	if !migrator.HasTable(&cacheNetworkPeerTraffic{}) {
		if err := migrator.CreateTable(&cacheNetworkPeerTraffic{}); err != nil {
			return fmt.Errorf("create network_peer_traffic: %w", err)
		}
	}
	return nil
}
