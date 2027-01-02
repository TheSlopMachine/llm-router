// Package record owns GORM persistence structs. Wire types live in
// internal/models. Converters stay in services and remain explicit.
package record

import (
	"time"
)

// InstanceSetting is the single instance row. The identifier is always 1.
type InstanceSetting struct {
	ID               int64  `gorm:"primaryKey;check:id = 1"`
	DisableTelemetry bool   `gorm:"not null"`
	ModelsFilter     string `gorm:"not null;check:models_filter IN ('all','enabled','disabled')"`
	ProxyMaxChecks   int    `gorm:"not null;default:0"`
	// ProxyDisabled and ProxyPoolDisabled store the proxy switches inverted so
	// that a zero row (fresh install, bootstrap) keeps the proxy subsystem on.
	ProxyDisabled     bool `gorm:"not null;default:false"`
	ProxyPoolDisabled bool `gorm:"not null;default:false"`
	// DirectIPv6 lets connections without a proxy use IPv6.
	DirectIPv6 bool `gorm:"column:direct_ipv6;not null;default:false"`
	// MaxUploadBytes caps one uploaded or inline attachment in bytes.
	MaxUploadBytes int64 `gorm:"column:max_upload_bytes;not null;default:33554432;check:max_upload_bytes >= 1048576 AND max_upload_bytes <= 536870912"`
	// FetchRemoteURLs lets plugins download public http(s) attachment URLs.
	FetchRemoteURLs bool `gorm:"column:fetch_remote_urls;not null;default:false"`
	// PluginsAutoUpdate installs compatible non-widening repository updates automatically.
	PluginsAutoUpdate bool `gorm:"column:plugins_auto_update;not null;default:false"`
	// TimeZone is the IANA zone of calendar periods. Empty follows the host.
	TimeZone string `gorm:"not null;default:''"`
	// WeekStart is a time.Weekday. The tag names no default: GORM would
	// store it in place of zero, which is Sunday.
	WeekStart int `gorm:"not null"`
	// LogLevel overrides LLM_ROUTER_LOG_LEVEL when non-empty.
	LogLevel  string    `gorm:"column:log_level;not null;default:'';check:log_level IN ('','debug','info','warn','error')"`
	UpdatedAt time.Time `gorm:"not null"`
}

// TableName pins the instance settings table name.
func (InstanceSetting) TableName() string {
	return "instance_settings"
}

// DashboardPassword is the single dashboard password row. The identifier is
// always 1. The dashboard has one operator, so there are no accounts.
type DashboardPassword struct {
	ID           int64     `gorm:"primaryKey;check:id = 1"`
	PasswordHash string    `gorm:"not null"`
	UpdatedAt    time.Time `gorm:"not null"`
}

// TableName pins the dashboard password table name.
func (DashboardPassword) TableName() string {
	return "dashboard_password"
}

// Session is one dashboard session. The token hash is the primary key so the
// plaintext token never lands in storage.
type Session struct {
	TokenHash  string    `gorm:"primaryKey"`
	CreatedAt  time.Time `gorm:"not null"`
	ExpiresAt  time.Time `gorm:"not null;index"`
	RememberMe bool      `gorm:"not null"`
}

// TableName pins the sessions table name.
func (Session) TableName() string {
	return "sessions"
}
