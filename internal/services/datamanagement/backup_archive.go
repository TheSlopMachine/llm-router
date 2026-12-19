package datamanagement

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
)

// A backup is a zip archive: manifest.json, data.json and one
// plugins/<plugin id>.lua per plugin uploaded by hand. Format version 1
// carried the source of every plugin; it still imports.
const (
	backupFormat        = "llm-router-backup"
	backupFormatVersion = 2
	manifestFileName    = "manifest.json"
	dataFileName        = "data.json"
	pluginSourcePrefix  = "plugins/"
	// MaxBackupBytes caps an uploaded backup.
	MaxBackupBytes = 128 << 20
	// maxArchiveEntryBytes caps one decompressed archive entry.
	maxArchiveEntryBytes = 64 << 20
	// maxArchiveTotalBytes caps the sum of all decompressed entries read from one archive.
	maxArchiveTotalBytes = 128 << 20
)

// PluginSourceFileName is the archive entry and download file name of a
// plugin's source: the plugin ID plus ".lua". IDs hold one slash
// (author/plugin), so inside the archive the source sits in a folder named
// after the author.
func PluginSourceFileName(pluginID string) string {
	return pluginID + ".lua"
}

// backupContent is a backup in domain shapes with its secrets open.
// Credentials, tokens and registry logins are empty in a backup without
// secrets; the Docker connection secrets are nil there.
type backupContent struct {
	createdAt         time.Time
	routerVersion     string
	sections          []Section
	secrets           SecretsMode
	settings          *models.RouterConfiguration
	docker            *dockerhost.Backup
	repositories      []*pluginrepo.RepoRecord
	plugins           []backupPlugin
	proxy             *models.ProxyPoolsBundle
	providers         []backupProvider
	virtualModels     []*models.VirtualModel
	tokens            []*models.RouterToken
	discoveredProxies *models.DiscoveredProxiesBundle
}

// backupPlugin is a plugin with its source. A store plugin of format version
// 2 has no source: it installs from its repository.
type backupPlugin struct {
	entry  pluginEntry
	source []byte
}

type backupProvider struct {
	instance      *models.ProviderInstance
	credentials   []*models.Credential
	overrides     []*models.ModelOverride
	virtualModels virtual.ProviderVirtualBackup
}

// has reports whether the backup holds a section.
func (content *backupContent) has(section Section) bool {
	return slices.Contains(content.sections, section)
}

// hasSecrets reports whether the backup carries the secret values.
func (content *backupContent) hasSecrets() bool {
	return content.secrets != SecretsNone
}

// info describes the backup for the import preview.
func (content *backupContent) info() BackupInfo {
	return BackupInfo{RouterVersion: content.routerVersion, CreatedAt: content.createdAt, Secrets: content.secrets, Sections: content.sections}
}

// writeBackupArchive encodes the content with its secrets sealed by codec.
func writeBackupArchive(content *backupContent, codec secretCodec, secrets SecretsManifest) ([]byte, error) {
	data, err := encodeArchiveData(content, codec)
	if err != nil {
		return nil, err
	}
	manifest := Manifest{
		Format:        backupFormat,
		Version:       backupFormatVersion,
		RouterVersion: content.routerVersion,
		CreatedAt:     content.createdAt,
		Sections:      content.sections,
		Secrets:       secrets,
	}
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	if err := writeJSONEntry(archive, manifestFileName, manifest); err != nil {
		return nil, err
	}
	if err := writeJSONEntry(archive, dataFileName, data); err != nil {
		return nil, err
	}
	for _, plugin := range content.plugins {
		if plugin.source == nil {
			continue
		}
		entry, err := archive.Create(pluginSourcePrefix + PluginSourceFileName(plugin.entry.ID))
		if err != nil {
			return nil, err
		}
		if _, err := entry.Write(plugin.source); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func writeJSONEntry(archive *zip.Writer, name string, value any) error {
	entry, err := archive.Create(name)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(entry)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func encodeArchiveData(content *backupContent, codec secretCodec) (*archiveData, error) {
	data := &archiveData{
		Settings:          content.settings,
		Repositories:      content.repositories,
		Proxy:             content.proxy,
		VirtualModels:     content.virtualModels,
		DiscoveredProxies: content.discoveredProxies,
	}
	if content.docker != nil {
		entry, err := encodeDocker(content.docker, codec, content.hasSecrets())
		if err != nil {
			return nil, err
		}
		data.Docker = entry
	}
	for _, plugin := range content.plugins {
		data.Plugins = append(data.Plugins, plugin.entry)
	}
	for _, provider := range content.providers {
		entry := providerEntry{Provider: provider.instance, Overrides: provider.overrides, VirtualModels: provider.virtualModels}
		for _, credential := range provider.credentials {
			sealed, err := codec.seal(credential.Data)
			if err != nil {
				return nil, err
			}
			entry.Credentials = append(entry.Credentials, credentialEntry{
				ID:             credential.ID,
				Label:          credential.Label,
				Data:           sealed,
				ExpiresAt:      credential.ExpiresAt,
				Disabled:       credential.Disabled,
				DisabledBy:     credential.DisabledBy,
				DisabledReason: credential.DisabledReason,
				DisabledAt:     credential.DisabledAt,
				Order:          credential.Order,
			})
		}
		data.Providers = append(data.Providers, entry)
	}
	for _, token := range content.tokens {
		sealed, err := codec.seal(token.TokenHash)
		if err != nil {
			return nil, err
		}
		data.Tokens = append(data.Tokens, tokenEntry{ID: token.ID, Name: token.Name, Hash: sealed, Rules: token.Rules, CreatedAt: token.CreatedAt})
	}
	return data, nil
}

func encodeDocker(backup *dockerhost.Backup, codec secretCodec, withSecrets bool) (*dockerEntry, error) {
	connection := backup.Connection
	entry := &dockerEntry{
		Endpoint:        connection.Endpoint,
		Namespace:       connection.Namespace,
		DialMode:        connection.DialMode,
		GatewayImage:    connection.GatewayImage,
		SSHHostKey:      connection.SSHHostKey,
		WSLDistribution: connection.WSLDistribution,
	}
	if !withSecrets {
		return entry, nil
	}
	sealed, err := codec.seal(dockerSecrets{
		TLSCA:          stringValue(connection.TLSCA),
		TLSCertificate: stringValue(connection.TLSCertificate),
		TLSKey:         stringValue(connection.TLSKey),
		SSHPrivateKey:  stringValue(connection.SSHPrivateKey),
		SSHPassphrase:  stringValue(connection.SSHPassphrase),
	})
	if err != nil {
		return nil, err
	}
	entry.Secrets = sealed
	for _, registry := range backup.Registries {
		sealedSecret, err := codec.seal(registry.Secret)
		if err != nil {
			return nil, err
		}
		entry.Registries = append(entry.Registries, registryEntry{Host: registry.Host, Username: registry.Username, Secret: sealedSecret})
	}
	return entry, nil
}

// readBackupArchive decodes an uploaded backup and opens its secrets.
func readBackupArchive(archiveBytes []byte, password string) (*backupContent, error) {
	archive, err := zip.NewReader(bytes.NewReader(archiveBytes), int64(len(archiveBytes)))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBackupInvalid, err)
	}
	entries := make(map[string]*zip.File, len(archive.File))
	for _, file := range archive.File {
		entries[file.Name] = file
	}
	var remainingBytes int64 = maxArchiveTotalBytes
	var manifest Manifest
	if err := readJSONEntry(entries, manifestFileName, &manifest, &remainingBytes); err != nil {
		return nil, err
	}
	if manifest.Format != backupFormat || manifest.Version < 1 || manifest.Version > backupFormatVersion {
		return nil, fmt.Errorf("%w: not an llm-router backup of format version 1 to %d", ErrBackupInvalid, backupFormatVersion)
	}
	for _, section := range manifest.Sections {
		if !slices.Contains(sectionOrder, section) {
			return nil, fmt.Errorf("%w: unknown section %q", ErrBackupInvalid, section)
		}
	}
	codec, err := importSecrets(manifest.Secrets, password)
	if err != nil {
		return nil, err
	}
	var data archiveData
	if err := readJSONEntry(entries, dataFileName, &data, &remainingBytes); err != nil {
		return nil, err
	}
	content := &backupContent{
		createdAt:         manifest.CreatedAt,
		routerVersion:     manifest.RouterVersion,
		sections:          orderedSections(manifest.Sections),
		secrets:           manifest.Secrets.Mode,
		settings:          data.Settings,
		repositories:      data.Repositories,
		proxy:             data.Proxy,
		virtualModels:     data.VirtualModels,
		discoveredProxies: data.DiscoveredProxies,
	}
	if data.Docker != nil {
		backup, err := decodeDocker(data.Docker, codec, content.hasSecrets())
		if err != nil {
			return nil, err
		}
		content.docker = backup
	}
	for _, plugin := range data.Plugins {
		file, ok := entries[pluginSourcePrefix+PluginSourceFileName(plugin.ID)]
		if !ok {
			// Without its source a plugin installs from the store repository
			// the backup carries.
			if !plugin.fromStore() || !slices.ContainsFunc(data.Repositories, func(repository *pluginrepo.RepoRecord) bool { return repository.ID == plugin.Origin.RepoID }) {
				return nil, fmt.Errorf("%w: plugin %q has neither its source nor its store repository", ErrBackupInvalid, plugin.ID)
			}
			content.plugins = append(content.plugins, backupPlugin{entry: plugin})
			continue
		}
		source, err := readArchiveEntryBudget(file, &remainingBytes)
		if err != nil {
			return nil, err
		}
		content.plugins = append(content.plugins, backupPlugin{entry: plugin, source: source})
	}
	for _, entry := range data.Providers {
		if entry.Provider == nil || entry.Provider.ID == "" {
			return nil, fmt.Errorf("%w: a provider has no identifier", ErrBackupInvalid)
		}
		provider := backupProvider{instance: entry.Provider, overrides: entry.Overrides, virtualModels: entry.VirtualModels}
		for _, credential := range entry.Credentials {
			var data map[string]any
			if err := codec.open(credential.Data, &data); err != nil {
				return nil, err
			}
			provider.credentials = append(provider.credentials, &models.Credential{
				ID:             credential.ID,
				ProviderID:     entry.Provider.ID,
				Label:          credential.Label,
				Data:           data,
				ExpiresAt:      credential.ExpiresAt,
				Disabled:       credential.Disabled,
				DisabledBy:     credential.DisabledBy,
				DisabledReason: credential.DisabledReason,
				DisabledAt:     credential.DisabledAt,
				Order:          credential.Order,
			})
		}
		content.providers = append(content.providers, provider)
	}
	for _, entry := range data.Tokens {
		var hash string
		if err := codec.open(entry.Hash, &hash); err != nil {
			return nil, err
		}
		content.tokens = append(content.tokens, &models.RouterToken{ID: entry.ID, Name: entry.Name, TokenHash: hash, Rules: entry.Rules, CreatedAt: entry.CreatedAt})
	}
	return content, nil
}

func decodeDocker(entry *dockerEntry, codec secretCodec, withSecrets bool) (*dockerhost.Backup, error) {
	backup := &dockerhost.Backup{Connection: dockerhost.ConnectionUpdate{
		Endpoint:        entry.Endpoint,
		Namespace:       entry.Namespace,
		DialMode:        entry.DialMode,
		GatewayImage:    entry.GatewayImage,
		SSHHostKey:      entry.SSHHostKey,
		WSLDistribution: entry.WSLDistribution,
	}}
	if !withSecrets {
		return backup, nil
	}
	var secrets dockerSecrets
	if err := codec.open(entry.Secrets, &secrets); err != nil {
		return nil, err
	}
	backup.Connection.TLSCA = &secrets.TLSCA
	backup.Connection.TLSCertificate = &secrets.TLSCertificate
	backup.Connection.TLSKey = &secrets.TLSKey
	backup.Connection.SSHPrivateKey = &secrets.SSHPrivateKey
	backup.Connection.SSHPassphrase = &secrets.SSHPassphrase
	backup.Registries = []dockerhost.RegistryBackup{}
	for _, registry := range entry.Registries {
		var secret string
		if err := codec.open(registry.Secret, &secret); err != nil {
			return nil, err
		}
		backup.Registries = append(backup.Registries, dockerhost.RegistryBackup{Host: registry.Host, Username: registry.Username, Secret: secret})
	}
	return backup, nil
}

// stringValue reads an optional string; nil reads empty.
func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func readJSONEntry(entries map[string]*zip.File, name string, target any, remainingBytes *int64) error {
	file, ok := entries[name]
	if !ok {
		return fmt.Errorf("%w: %s is missing", ErrBackupInvalid, name)
	}
	content, err := readArchiveEntryBudget(file, remainingBytes)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(content, target); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrBackupInvalid, name, err)
	}
	return nil
}

// readArchiveEntry reads one entry, refusing one that decompresses beyond
// maxArchiveEntryBytes.
func readArchiveEntry(file *zip.File) ([]byte, error) {
	remaining := int64(maxArchiveTotalBytes)
	return readArchiveEntryBudget(file, &remaining)
}

// readArchiveEntryBudget reads one entry while enforcing both the per-entry
// and total archive decompression limits.
func readArchiveEntryBudget(file *zip.File, remainingBytes *int64) ([]byte, error) {
	limit := int64(maxArchiveEntryBytes)
	if remainingBytes != nil && *remainingBytes < limit {
		limit = *remainingBytes
	}
	if limit < 0 {
		return nil, fmt.Errorf("%w: archive exceeds %d bytes", ErrBackupInvalid, maxArchiveTotalBytes)
	}
	reader, err := file.Open()
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrBackupInvalid, file.Name, err)
	}
	defer reader.Close()
	content, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrBackupInvalid, file.Name, err)
	}
	if int64(len(content)) > limit {
		if remainingBytes != nil && limit < maxArchiveEntryBytes {
			return nil, fmt.Errorf("%w: archive exceeds %d bytes", ErrBackupInvalid, maxArchiveTotalBytes)
		}
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", ErrBackupInvalid, file.Name, maxArchiveEntryBytes)
	}
	if remainingBytes != nil {
		*remainingBytes -= int64(len(content))
	}
	return content, nil
}

// orderedSections returns the known sections of the list in restore order,
// each once.
func orderedSections(sections []Section) []Section {
	ordered := []Section{}
	for _, section := range sectionOrder {
		if slices.Contains(sections, section) {
			ordered = append(ordered, section)
		}
	}
	return ordered
}
