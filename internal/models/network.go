package models

import "time"

// NetworkView is one router network this router belongs to, as the Network
// page shows it.
type NetworkView struct {
	ID            string              `json:"id"`
	Name          string              `json:"name"`
	Slug          string              `json:"slug"`
	ProviderID    string              `json:"provider_id"`
	NodeID        string              `json:"node_id"`
	NodeName      string              `json:"node_name"`
	PublicAddress string              `json:"public_address"`
	Reachable     bool                `json:"reachable"`
	ModelCount    int                 `json:"model_count"`
	JoinedAt      time.Time           `json:"joined_at"`
	Members       []NetworkMember     `json:"members"`
	Shares        []NetworkShare      `json:"shares"`
	Invites       []NetworkInviteView `json:"invites"`
	// RemovedBy names the member that removed this node; empty while the
	// node is a member.
	RemovedBy string `json:"removed_by,omitempty"`
}

// NetworkMember is one node of a network.
type NetworkMember struct {
	NodeID string `json:"node_id"`
	Name   string `json:"name"`
	Local  bool   `json:"local"`
	// Connection is "local", "direct", "relayed" or "offline".
	Connection string `json:"connection"`
	// Relay names the node a relayed connection goes through.
	Relay           string    `json:"relay,omitempty"`
	RoundTripMillis int64     `json:"round_trip_millis"`
	Address         string    `json:"address"`
	Reachable       bool      `json:"reachable"`
	Providers       int       `json:"providers"`
	FreeKeys        int       `json:"free_keys"`
	Served          int64     `json:"served"`
	Sent            int64     `json:"sent"`
	AdmittedBy      string    `json:"admitted_by"`
	Problem         string    `json:"problem,omitempty"`
	LastSeen        time.Time `json:"last_seen"`
}

// NetworkShare is one local provider this router offers to a network.
type NetworkShare struct {
	ID             string    `json:"id"`
	ProviderID     string    `json:"provider_id"`
	ProviderName   string    `json:"provider_name"`
	AllModels      bool      `json:"all_models"`
	Models         []string  `json:"models"`
	AllCredentials bool      `json:"all_credentials"`
	CredentialIDs  []string  `json:"credential_ids"`
	MaxConcurrent  int       `json:"max_concurrent"`
	FreeKeys       int       `json:"free_keys"`
	TotalKeys      int       `json:"total_keys"`
	Served         int64     `json:"served"`
	CreatedAt      time.Time `json:"created_at"`
}

// NetworkShareInput creates or replaces a share. MaxConcurrent 0 means no
// limit.
type NetworkShareInput struct {
	ProviderID     string   `json:"provider_id"`
	AllModels      bool     `json:"all_models"`
	Models         []string `json:"models"`
	AllCredentials bool     `json:"all_credentials"`
	CredentialIDs  []string `json:"credential_ids"`
	MaxConcurrent  int      `json:"max_concurrent"`
}

// NetworkInviteView is one open invite this node issued.
type NetworkInviteView struct {
	ID        string    `json:"id"`
	UsesLeft  int       `json:"uses_left"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// NetworkInviteCreated carries a new invite code. The code is shown once.
type NetworkInviteCreated struct {
	ID        string    `json:"id"`
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
	// Unverified reports that no peer has dialed any address in the code yet.
	Unverified bool `json:"unverified"`
}

// NetworkCreateInput creates a network with this router as its founder.
type NetworkCreateInput struct {
	Name     string `json:"name"`
	NodeName string `json:"node_name"`
}

// NetworkJoinInput joins a network with an invite code.
type NetworkJoinInput struct {
	Invite   string `json:"invite"`
	NodeName string `json:"node_name"`
}

// NetworkInvitePreview is what a pasted invite code says before joining.
type NetworkInvitePreview struct {
	NetworkName string `json:"network_name"`
	IssuerName  string `json:"issuer_name"`
	Addresses   int    `json:"addresses"`
}

// NetworkUpdateInput changes this node inside a network. Nil keeps a field.
type NetworkUpdateInput struct {
	NodeName      *string `json:"node_name,omitempty"`
	PublicAddress *string `json:"public_address,omitempty"`
}

// NetworkInviteInput issues an invite.
type NetworkInviteInput struct {
	SingleUse bool `json:"single_use"`
}

// NetworkReachability is the verdict of a dial-back check.
type NetworkReachability struct {
	Reachable bool   `json:"reachable"`
	Checker   string `json:"checker,omitempty"`
	Reason    string `json:"reason,omitempty"`
}
