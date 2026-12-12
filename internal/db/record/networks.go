package record

import (
	"time"

	// Registers the credential_cipher serializer used by Network.PrivateKey.
	_ "github.com/TheSlopMachine/llm-router/internal/credentialcipher"
)

// Network is one membership of this router in a router network. The id is
// the SHA-256 of the founder's genesis record. PrivateKey is the Ed25519
// seed of this node's identity in the network, sealed at rest.
type Network struct {
	ID            string    `gorm:"primaryKey"`
	Name          string    `gorm:"not null"`
	Slug          string    `gorm:"not null;uniqueIndex"`
	NodeID        string    `gorm:"not null"`
	NodeName      string    `gorm:"not null"`
	PrivateKey    string    `gorm:"serializer:credential_cipher;not null"`
	PublicAddress string    `gorm:"not null"`
	Sequence      int64     `gorm:"not null"`
	JoinedAt      time.Time `gorm:"not null"`
}

// TableName pins the networks table name.
func (Network) TableName() string {
	return "networks"
}

// NetworkRosterRecord is one signed roster record. Body holds the canonical
// bytes the signature covers, so a record forwarded by any member verifies
// the same way everywhere.
type NetworkRosterRecord struct {
	NetworkID      string  `gorm:"primaryKey"`
	Network        Network `gorm:"foreignKey:NetworkID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	SignerNodeID   string  `gorm:"primaryKey"`
	SignerSequence int64   `gorm:"primaryKey"`
	Body           []byte  `gorm:"not null"`
	Signature      []byte  `gorm:"not null"`
}

// TableName pins the network roster records table name.
func (NetworkRosterRecord) TableName() string {
	return "network_roster_records"
}

// NetworkInvite is one invite this node issued. The private seed of the
// invite key lives only in the invite code.
type NetworkInvite struct {
	ID        string    `gorm:"primaryKey"`
	NetworkID string    `gorm:"not null;index"`
	Network   Network   `gorm:"foreignKey:NetworkID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	PublicKey []byte    `gorm:"not null"`
	UsesLeft  int       `gorm:"not null"`
	ExpiresAt time.Time `gorm:"not null"`
	CreatedAt time.Time `gorm:"not null"`
}

// TableName pins the network invites table name.
func (NetworkInvite) TableName() string {
	return "network_invites"
}

// NetworkShare offers one local provider to one network.
type NetworkShare struct {
	ID             string           `gorm:"primaryKey"`
	NetworkID      string           `gorm:"not null;uniqueIndex:idx_network_shares_provider"`
	Network        Network          `gorm:"foreignKey:NetworkID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	ProviderID     string           `gorm:"not null;uniqueIndex:idx_network_shares_provider"`
	Provider       ProviderInstance `gorm:"foreignKey:ProviderID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	AllModels      bool             `gorm:"not null"`
	AllCredentials bool             `gorm:"not null"`
	MaxConcurrent  int              `gorm:"not null"`
	CreatedAt      time.Time        `gorm:"not null"`
}

// TableName pins the network shares table name.
func (NetworkShare) TableName() string {
	return "network_shares"
}

// NetworkShareModel picks one model of a share. The model name stays a soft
// reference: model names outlive catalog rows.
type NetworkShareModel struct {
	ShareID string       `gorm:"primaryKey"`
	Share   NetworkShare `gorm:"foreignKey:ShareID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	Model   string       `gorm:"primaryKey"`
}

// TableName pins the network share models table name.
func (NetworkShareModel) TableName() string {
	return "network_share_models"
}

// NetworkShareCredential picks one credential of a share.
type NetworkShareCredential struct {
	ShareID      string       `gorm:"primaryKey"`
	Share        NetworkShare `gorm:"foreignKey:ShareID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	CredentialID string       `gorm:"primaryKey"`
	Credential   Credential   `gorm:"foreignKey:CredentialID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
}

// TableName pins the network share credentials table name.
func (NetworkShareCredential) TableName() string {
	return "network_share_credentials"
}

// NetworkNodeState is the last signed state this node holds for a member.
// It lives in the cache file so a restarted router still knows where to
// dial; peers send fresher states once links are up.
type NetworkNodeState struct {
	NetworkID string `gorm:"primaryKey"`
	NodeID    string `gorm:"primaryKey"`
	Body      []byte `gorm:"not null"`
	Signature []byte `gorm:"not null"`
}

// TableName pins the network node states table name.
func (NetworkNodeState) TableName() string {
	return "network_node_states"
}

// NetworkPeerTraffic counts requests exchanged with one peer in one hour.
// Served counts requests this node ran for the peer, Sent the requests it
// sent to the peer. Rows live in the cache file and are pruned by age.
type NetworkPeerTraffic struct {
	NetworkID string    `gorm:"primaryKey"`
	NodeID    string    `gorm:"primaryKey"`
	Hour      time.Time `gorm:"primaryKey;index"`
	Served    int64     `gorm:"not null"`
	Sent      int64     `gorm:"not null"`
	Failed    int64     `gorm:"not null"`
}

// TableName pins the network peer traffic table name.
func (NetworkPeerTraffic) TableName() string {
	return "network_peer_traffic"
}
