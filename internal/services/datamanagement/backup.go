package datamanagement

import (
	"encoding/json"
	"time"

	stdErrors "errors"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
)

// Section is one part of a backup. Sections restore in sectionOrder: each one
// references only sections before it.
type Section string

const (
	SectionSettings          Section = "settings"
	SectionDocker            Section = "docker"
	SectionPlugins           Section = "plugins"
	SectionProxy             Section = "proxy"
	SectionProviders         Section = "providers"
	SectionVirtualModels     Section = "virtual_models"
	SectionTokens            Section = "tokens"
	SectionDiscoveredProxies Section = "discovered_proxies"
)

// sectionOrder is the restore order and the order of every section list.
var sectionOrder = []Section{
	SectionSettings,
	SectionDocker,
	SectionPlugins,
	SectionProxy,
	SectionProviders,
	SectionVirtualModels,
	SectionTokens,
	SectionDiscoveredProxies,
}

// sectionRequirements lists the sections a section needs: a provider needs
// the plugin serving its type and the proxy pool it routes through. An export
// of a section carries them. An import of a section brings from them what it
// needs.
var sectionRequirements = map[Section][]Section{
	SectionProviders: {SectionPlugins, SectionProxy},
}

// secretSections exist only in a backup with secrets: a token without its
// hash cannot be restored.
var secretSections = []Section{SectionTokens}

// SecretsMode says how a backup carries the values the router encrypts at
// rest: credential data, Docker connection and registry secrets, and token
// hashes.
type SecretsMode string

const (
	// SecretsRouterKey seals secrets with the router's credential key: the
	// backup restores only on a router with that key.
	SecretsRouterKey SecretsMode = "router_key"
	// SecretsPassword seals secrets with a key derived from a password.
	SecretsPassword SecretsMode = "password"
	// SecretsPlain writes secrets as plain text.
	SecretsPlain SecretsMode = "plain"
	// SecretsNone leaves secrets out: no credentials, no tokens, no registry
	// logins and no Docker connection secrets.
	SecretsNone SecretsMode = "none"
)

// ImportMode says what an import does with stored items the backup lacks.
type ImportMode string

const (
	// ImportMerge adds new items, updates changed ones and keeps the rest.
	ImportMerge ImportMode = "merge"
	// ImportRestore also removes stored items of the chosen sections that the
	// backup lacks.
	ImportRestore ImportMode = "restore"
)

// Errors of a backup the import cannot read. The dashboard answers each with
// its own error code.
var (
	ErrBackupInvalid          = stdErrors.New("invalid backup file")
	ErrBackupPasswordRequired = stdErrors.New("this backup is encrypted with a password")
	ErrBackupPasswordWrong    = stdErrors.New("wrong backup password")
	ErrBackupKeyMismatch      = stdErrors.New("this backup is encrypted with the key of another router")
)

// Manifest is manifest.json of a backup archive.
type Manifest struct {
	Format        string          `json:"format"`
	Version       int             `json:"version"`
	RouterVersion string          `json:"router_version"`
	CreatedAt     time.Time       `json:"created_at"`
	Sections      []Section       `json:"sections"`
	Secrets       SecretsManifest `json:"secrets"`
}

// SecretsManifest describes the secret encryption. Check is a known value
// sealed like every secret: it opens only with the right key or password.
type SecretsManifest struct {
	Mode          SecretsMode    `json:"mode"`
	Check         SecretValue    `json:"check,omitempty"`
	KeyDerivation *KeyDerivation `json:"key_derivation,omitempty"`
}

// KeyDerivation holds the Argon2id parameters of a password backup.
type KeyDerivation struct {
	Algorithm string `json:"algorithm"`
	Salt      []byte `json:"salt"`
	Time      uint32 `json:"time"`
	MemoryKiB uint32 `json:"memory_kib"`
	Threads   uint8  `json:"threads"`
}

// SecretValue is a secret in data.json: the JSON value itself in a plain
// backup, a sealed JSON string in an encrypted one.
type SecretValue = json.RawMessage

// archiveData is data.json of a backup archive. The source of a plugin
// uploaded by hand travels as a separate archive entry. A store plugin
// travels as a reference and installs from its repository.
type archiveData struct {
	Settings          *models.RouterConfiguration     `json:"settings,omitempty"`
	Docker            *dockerEntry                    `json:"docker,omitempty"`
	Repositories      []*pluginrepo.RepoRecord        `json:"repositories,omitempty"`
	Plugins           []pluginEntry                   `json:"plugins,omitempty"`
	Proxy             *models.ProxyPoolsBundle        `json:"proxy,omitempty"`
	Providers         []providerEntry                 `json:"providers,omitempty"`
	VirtualModels     []*models.VirtualModel          `json:"virtual_models,omitempty"`
	Tokens            []tokenEntry                    `json:"tokens,omitempty"`
	DiscoveredProxies *models.DiscoveredProxiesBundle `json:"discovered_proxies,omitempty"`
}

type dockerEntry struct {
	Endpoint        string          `json:"endpoint"`
	Namespace       string          `json:"namespace"`
	DialMode        string          `json:"dial_mode"`
	GatewayImage    string          `json:"gateway_image"`
	SSHHostKey      string          `json:"ssh_host_key"`
	WSLDistribution string          `json:"wsl_distribution"`
	Secrets         SecretValue     `json:"secrets,omitempty"`
	Registries      []registryEntry `json:"registries,omitempty"`
}

type registryEntry struct {
	Host     string      `json:"host"`
	Username string      `json:"username"`
	Secret   SecretValue `json:"secret"`
}

// dockerSecrets is the sealed part of dockerEntry.
type dockerSecrets struct {
	TLSCA          string `json:"tls_ca"`
	TLSCertificate string `json:"tls_certificate"`
	TLSKey         string `json:"tls_key"`
	SSHPrivateKey  string `json:"ssh_private_key"`
	SSHPassphrase  string `json:"ssh_passphrase"`
}

// pluginEntry is one plugin in data.json. A store plugin installs from
// Origin only when it requests the permissions of PermissionsDigest.
type pluginEntry struct {
	ID                string                 `json:"id"`
	Version           string                 `json:"version"`
	TypeKeys          []string               `json:"type_keys"`
	Origin            luaplugin.PluginOrigin `json:"origin"`
	Disabled          bool                   `json:"disabled"`
	PermissionsDigest string                 `json:"permissions_digest,omitempty"`
}

// fromStore reports whether the plugin came from a store repository.
func (entry pluginEntry) fromStore() bool {
	return !entry.Origin.Manual && entry.Origin.RepoID != "" && entry.Origin.Path != ""
}

type providerEntry struct {
	Provider      *models.ProviderInstance      `json:"provider"`
	Credentials   []credentialEntry             `json:"credentials,omitempty"`
	Overrides     []*models.ModelOverride       `json:"overrides,omitempty"`
	VirtualModels virtual.ProviderVirtualBackup `json:"virtual_models"`
}

type credentialEntry struct {
	ID             string      `json:"id"`
	Label          string      `json:"label"`
	Data           SecretValue `json:"data"`
	ExpiresAt      *time.Time  `json:"expires_at,omitempty"`
	Disabled       bool        `json:"disabled,omitempty"`
	DisabledBy     string      `json:"disabled_by,omitempty"`
	DisabledReason string      `json:"disabled_reason,omitempty"`
	DisabledAt     *time.Time  `json:"disabled_at,omitempty"`
	Order          int         `json:"order,omitempty"`
}

type tokenEntry struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	Hash      SecretValue        `json:"hash"`
	Rules     models.AccessRules `json:"rules"`
	CreatedAt time.Time          `json:"created_at"`
}

// ExportOptions selects what an export holds. ProviderIDs limits the
// providers section and the plugins and proxy pools it needs to those
// providers.
type ExportOptions struct {
	Sections    []Section   `json:"sections"`
	ProviderIDs []string    `json:"provider_ids,omitempty"`
	Secrets     SecretsMode `json:"secrets"`
	Password    string      `json:"password,omitempty"`
}

// ImportOptions selects what an import applies. Empty Sections means every
// section of the backup. A chosen section brings from the sections it
// requires only the items it needs, and those are never removed.
type ImportOptions struct {
	Mode     ImportMode `json:"mode"`
	Sections []Section  `json:"sections,omitempty"`
}

// ItemKind names what an import counts inside a section.
type ItemKind string

const (
	KindSettings          ItemKind = "settings"
	KindDockerConnection  ItemKind = "docker_connection"
	KindRegistries        ItemKind = "registries"
	KindRepositories      ItemKind = "repositories"
	KindPlugins           ItemKind = "plugins"
	KindProxySettings     ItemKind = "proxy_settings"
	KindProxyPools        ItemKind = "proxy_pools"
	KindProviders         ItemKind = "providers"
	KindCredentials       ItemKind = "credentials"
	KindVirtualModels     ItemKind = "virtual_models"
	KindTokens            ItemKind = "tokens"
	KindDiscoveredProxies ItemKind = "discovered_proxies"
)

// ItemCounts counts what an import does with the items of one kind.
type ItemCounts struct {
	Kind      ItemKind `json:"kind"`
	Created   int      `json:"created"`
	Updated   int      `json:"updated"`
	Unchanged int      `json:"unchanged"`
	Removed   int      `json:"removed"`
}

// SectionCounts groups the item counts of one section.
type SectionCounts struct {
	Section Section      `json:"section"`
	Items   []ItemCounts `json:"items"`
}

// WarningCode names a backup item an import changes or skips because what it
// references is missing.
type WarningCode string

const (
	// WarningMissingPlugin: no plugin serves the provider's type; the
	// provider is skipped.
	WarningMissingPlugin WarningCode = "missing_plugin"
	// WarningMissingProxyPool: the provider's proxy pool is missing; the
	// provider routes without it.
	WarningMissingProxyPool WarningCode = "missing_proxy_pool"
	// WarningMissingProvider: a virtual model member or a token rule names a
	// missing provider; the reference is dropped.
	WarningMissingProvider WarningCode = "missing_provider"
	// WarningMissingCredential: a token rule names a missing credential; the
	// reference is dropped.
	WarningMissingCredential WarningCode = "missing_credential"
	// WarningOlderPlugin: the stored plugin is newer than the backup's; a
	// merge keeps the stored one.
	WarningOlderPlugin WarningCode = "older_plugin"
	// WarningPluginTypeTaken: another stored plugin serves a type of the
	// backup plugin; the backup plugin is skipped.
	WarningPluginTypeTaken WarningCode = "plugin_type_taken"
)

// ImportWarning is one item the import changes or skips. Item names the
// backup item, Target what it references.
type ImportWarning struct {
	Section Section     `json:"section"`
	Code    WarningCode `json:"code"`
	Item    string      `json:"item"`
	Target  string      `json:"target"`
}

// BackupInfo describes a backup file.
type BackupInfo struct {
	RouterVersion string      `json:"router_version"`
	CreatedAt     time.Time   `json:"created_at"`
	Secrets       SecretsMode `json:"secrets"`
	Sections      []Section   `json:"sections"`
}

// ImportPreview is what an import with the given options would do.
type ImportPreview struct {
	Backup   BackupInfo      `json:"backup"`
	Sections []SectionCounts `json:"sections"`
	Warnings []ImportWarning `json:"warnings"`
}

// ImportFailure names the step an import stopped at.
type ImportFailure struct {
	Section Section  `json:"section"`
	Kind    ItemKind `json:"kind"`
	Item    string   `json:"item"`
	Error   string   `json:"error"`
}

// ImportResult counts what an import did. Failure is set when it stopped
// early; the counts then cover the steps done before it. A repeated import
// of the same file finishes the rest.
type ImportResult struct {
	Sections []SectionCounts `json:"sections"`
	Failure  *ImportFailure  `json:"failure,omitempty"`
}
