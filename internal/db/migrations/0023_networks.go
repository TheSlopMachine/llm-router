// Networks owns migration version 20 of the durable database.
//
// Version 20 creates the router network tables: networks (one row per
// membership with its sealed node key), network_roster_records (signed
// membership records), network_invites (invites this node issued) and
// network_shares with network_share_models and network_share_credentials
// (local providers offered to a network).
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type networkSnapshot struct {
	ID            string    `gorm:"primaryKey"`
	Name          string    `gorm:"not null"`
	Slug          string    `gorm:"not null;uniqueIndex"`
	NodeID        string    `gorm:"not null"`
	NodeName      string    `gorm:"not null"`
	PrivateKey    string    `gorm:"not null"`
	PublicAddress string    `gorm:"not null"`
	Sequence      int64     `gorm:"not null"`
	JoinedAt      time.Time `gorm:"not null"`
}

// TableName pins the networks table name.
func (networkSnapshot) TableName() string {
	return "networks"
}

type networkRosterRecordSnapshot struct {
	NetworkID      string          `gorm:"primaryKey"`
	Network        networkSnapshot `gorm:"foreignKey:NetworkID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	SignerNodeID   string          `gorm:"primaryKey"`
	SignerSequence int64           `gorm:"primaryKey"`
	Body           []byte          `gorm:"not null"`
	Signature      []byte          `gorm:"not null"`
}

// TableName pins the network roster records table name.
func (networkRosterRecordSnapshot) TableName() string {
	return "network_roster_records"
}

type networkInviteSnapshot struct {
	ID        string          `gorm:"primaryKey"`
	NetworkID string          `gorm:"not null;index"`
	Network   networkSnapshot `gorm:"foreignKey:NetworkID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	PublicKey []byte          `gorm:"not null"`
	UsesLeft  int             `gorm:"not null"`
	ExpiresAt time.Time       `gorm:"not null"`
	CreatedAt time.Time       `gorm:"not null"`
}

// TableName pins the network invites table name.
func (networkInviteSnapshot) TableName() string {
	return "network_invites"
}

type networkShareSnapshot struct {
	ID             string                   `gorm:"primaryKey"`
	NetworkID      string                   `gorm:"not null;uniqueIndex:idx_network_shares_provider"`
	Network        networkSnapshot          `gorm:"foreignKey:NetworkID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	ProviderID     string                   `gorm:"not null;uniqueIndex:idx_network_shares_provider"`
	Provider       providerInstanceSnapshot `gorm:"foreignKey:ProviderID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	AllModels      bool                     `gorm:"not null"`
	AllCredentials bool                     `gorm:"not null"`
	MaxConcurrent  int                      `gorm:"not null"`
	CreatedAt      time.Time                `gorm:"not null"`
}

// TableName pins the network shares table name.
func (networkShareSnapshot) TableName() string {
	return "network_shares"
}

type networkShareModelSnapshot struct {
	ShareID string               `gorm:"primaryKey"`
	Share   networkShareSnapshot `gorm:"foreignKey:ShareID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	Model   string               `gorm:"primaryKey"`
}

// TableName pins the network share models table name.
func (networkShareModelSnapshot) TableName() string {
	return "network_share_models"
}

type networkShareCredentialSnapshot struct {
	ShareID      string               `gorm:"primaryKey"`
	Share        networkShareSnapshot `gorm:"foreignKey:ShareID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	CredentialID string               `gorm:"primaryKey"`
	Credential   credentialSnapshot   `gorm:"foreignKey:CredentialID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
}

// TableName pins the network share credentials table name.
func (networkShareCredentialSnapshot) TableName() string {
	return "network_share_credentials"
}

func upNetworks(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	tables := []struct {
		name  string
		model any
	}{
		{"networks", &networkSnapshot{}},
		{"network_roster_records", &networkRosterRecordSnapshot{}},
		{"network_invites", &networkInviteSnapshot{}},
		{"network_shares", &networkShareSnapshot{}},
		{"network_share_models", &networkShareModelSnapshot{}},
		{"network_share_credentials", &networkShareCredentialSnapshot{}},
	}
	for _, table := range tables {
		if migrator.HasTable(table.model) {
			continue
		}
		if err := migrator.CreateTable(table.model); err != nil {
			return fmt.Errorf("create %s: %w", table.name, err)
		}
	}
	return nil
}
