package record

import (
	"time"
)

// PluginCatalog keeps what the last catalog fetch of a provider said beyond
// the model cards. Credentials is JSON: the ids of the credentials that list
// each model, absent when the provider lists models once for all credentials.
// Groups is JSON: the meter group of each model that has one.
type PluginCatalog struct {
	ProviderID  string `gorm:"primaryKey"`
	Credentials []byte `gorm:""`
	Groups      []byte `gorm:"not null"`
}

// TableName pins the plugin catalogs table name.
func (PluginCatalog) TableName() string {
	return "plugin_catalogs"
}

// ModelOverride is the per-provider admin override for one model: disabled
// from routing, hidden from API model listings, registered as custom, or
// display-adjusted. Lists normalize into child rows because the router
// filters on them.
type ModelOverride struct {
	ProviderID  string           `gorm:"primaryKey"`
	Provider    ProviderInstance `gorm:"foreignKey:ProviderID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	ModelName   string           `gorm:"primaryKey"`
	Disabled    bool             `gorm:"not null"`
	Hidden      bool             `gorm:"not null;default:false"`
	Custom      bool             `gorm:"not null"`
	DisplayName string           `gorm:"not null"`
}

// TableName pins the model overrides table name.
func (ModelOverride) TableName() string {
	return "model_overrides"
}

// ModelOverrideCapability is one capability chip on an override.
type ModelOverrideCapability struct {
	ProviderID string        `gorm:"primaryKey"`
	ModelName  string        `gorm:"primaryKey"`
	Override   ModelOverride `gorm:"foreignKey:ProviderID,ModelName;references:ProviderID,ModelName;belongsTo;constraint:OnDelete:CASCADE"`
	Capability string        `gorm:"primaryKey"`
}

// TableName pins the model override capabilities table name.
func (ModelOverrideCapability) TableName() string {
	return "model_override_capabilities"
}

// ModelOverrideModality is one verified modality on an override.
type ModelOverrideModality struct {
	ProviderID string        `gorm:"primaryKey"`
	ModelName  string        `gorm:"primaryKey"`
	Override   ModelOverride `gorm:"foreignKey:ProviderID,ModelName;references:ProviderID,ModelName;belongsTo;constraint:OnDelete:CASCADE"`
	Direction  string        `gorm:"primaryKey;check:direction IN ('input','output')"`
	Modality   string        `gorm:"primaryKey"`
}

// TableName pins the model override modalities table name.
func (ModelOverrideModality) TableName() string {
	return "model_override_modalities"
}

// ModelImport marks one model that a provider's model import already
// handled. An import probes only the listed models that have no row. Rows
// outlive snapshot invalidation and clear with the provider.
type ModelImport struct {
	ProviderID string `gorm:"primaryKey"`
	ModelName  string `gorm:"primaryKey"`
}

// TableName pins the model imports table name.
func (ModelImport) TableName() string {
	return "model_imports"
}

// ModelRecheck tracks one model whose health check failed with a non-terminal
// error and is scheduled for a follow-up check. Composite primary key prevents
// duplicate entries per model.
type ModelRecheck struct {
	ProviderID  string    `gorm:"primaryKey"`
	ModelName   string    `gorm:"primaryKey"`
	Endpoint    string    `gorm:"not null"`
	NextCheckAt time.Time `gorm:"not null;index"`
	LastCode    string    `gorm:"not null;default:''"`
	UpdatedAt   time.Time `gorm:"not null"`
}

// TableName pins the model rechecks table name.
func (ModelRecheck) TableName() string {
	return "model_rechecks"
}

// ModelCheckState stores the latest health probe outcome for one model and
// credential. An empty CredentialID stores a provider-level check without a
// single credential scope.
type ModelCheckState struct {
	ProviderID   string    `gorm:"primaryKey"`
	ModelName    string    `gorm:"primaryKey"`
	CredentialID string    `gorm:"primaryKey"`
	OK           bool      `gorm:"not null"`
	LatencyMs    int64     `gorm:"not null"`
	Code         string    `gorm:"not null;default:''"`
	Summary      string    `gorm:"not null;default:''"`
	Error        string    `gorm:"not null;default:''"`
	CheckedAt    time.Time `gorm:"not null"`
}

// TableName pins the model check states table name.
func (ModelCheckState) TableName() string {
	return "model_check_states"
}

// Dataset is the last download of one public data file, such as the model
// ranking. The embedded snapshot serves while the row is missing.
type Dataset struct {
	Name         string    `gorm:"primaryKey"`
	Body         []byte    `gorm:"not null"`
	DownloadedAt time.Time `gorm:"not null"`
}

// TableName pins the datasets table name.
func (Dataset) TableName() string {
	return "datasets"
}

// ModelInfoSnapshot is one provider's model metadata cache header.
type ModelInfoSnapshot struct {
	ProviderID string           `gorm:"primaryKey"`
	Provider   ProviderInstance `gorm:"foreignKey:ProviderID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	CachedAt   time.Time        `gorm:"not null"`
}

// TableName pins the model info snapshots table name.
func (ModelInfoSnapshot) TableName() string {
	return "model_info_snapshots"
}

// ModelInfo is one cached upstream model row. SupportedParameters and
// Reasoning stay JSON because the vocabulary is upstream-defined. RankAnchor
// and Pricing are JSON too: nothing queries inside them.
type ModelInfo struct {
	ProviderID          string            `gorm:"primaryKey"`
	Snapshot            ModelInfoSnapshot `gorm:"foreignKey:ProviderID;references:ProviderID;belongsTo;constraint:OnDelete:CASCADE"`
	ModelName           string            `gorm:"primaryKey"`
	DisplayName         string            `gorm:"not null"`
	Description         string            `gorm:"not null"`
	RequestsPerMinute   int64             `gorm:"not null"`
	TokensPerMinute     int64             `gorm:"not null"`
	RequestsPerDay      int64             `gorm:"not null"`
	ContextWindow       int64             `gorm:"not null"`
	MaxTokens           int64             `gorm:"not null"`
	SupportedParameters []string          `gorm:"serializer:json"`
	Reasoning           []byte            `gorm:""`
	Streaming           *bool             `gorm:""`
	MaxMessages         int64             `gorm:"not null;default:0"`
	RankAnchor          []byte            `gorm:""`
	Pricing             []byte            `gorm:""`
	MeterGroup          string            `gorm:"not null;default:''"`
	CredentialCount     int               `gorm:"not null;default:0"`
}

// TableName pins the model infos table name.
func (ModelInfo) TableName() string {
	return "model_infos"
}

// ModelInfoCapability is one capability chip on a cached model.
type ModelInfoCapability struct {
	ProviderID string    `gorm:"primaryKey"`
	ModelName  string    `gorm:"primaryKey"`
	Model      ModelInfo `gorm:"foreignKey:ProviderID,ModelName;references:ProviderID,ModelName;belongsTo;constraint:OnDelete:CASCADE"`
	Capability string    `gorm:"primaryKey"`
}

// TableName pins the model info capabilities table name.
func (ModelInfoCapability) TableName() string {
	return "model_info_capabilities"
}

// ModelInfoModality is one modality on a cached model.
type ModelInfoModality struct {
	ProviderID string    `gorm:"primaryKey"`
	ModelName  string    `gorm:"primaryKey"`
	Model      ModelInfo `gorm:"foreignKey:ProviderID,ModelName;references:ProviderID,ModelName;belongsTo;constraint:OnDelete:CASCADE"`
	Direction  string    `gorm:"primaryKey;check:direction IN ('input','output')"`
	Modality   string    `gorm:"primaryKey"`
}

// TableName pins the model info modalities table name.
func (ModelInfoModality) TableName() string {
	return "model_info_modalities"
}

// ModelInfoEndpoint is one served endpoint on a cached model.
type ModelInfoEndpoint struct {
	ProviderID string    `gorm:"primaryKey"`
	ModelName  string    `gorm:"primaryKey"`
	Model      ModelInfo `gorm:"foreignKey:ProviderID,ModelName;references:ProviderID,ModelName;belongsTo;constraint:OnDelete:CASCADE"`
	Endpoint   string    `gorm:"primaryKey"`
}

// TableName pins the model info endpoints table name.
func (ModelInfoEndpoint) TableName() string {
	return "model_info_endpoints"
}
