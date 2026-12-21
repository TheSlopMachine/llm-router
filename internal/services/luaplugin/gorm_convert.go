package luaplugin

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/db/record"
)

// storedLibrary is one locked library file in the declarations column.
type storedLibrary struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Origin  string `json:"origin"`
	Source  string `json:"source"`
}

// storedDeclarations is the shape of the declarations column. A 2.x row
// has no descriptor and reads as incompatible; its handlers map still names
// the provider keys it serves.
type storedDeclarations struct {
	Descriptor *Descriptor         `json:"descriptor"`
	Libraries  []storedLibrary     `json:"libraries"`
	Homepage   string              `json:"homepage,omitempty"`
	Handlers   map[string][]string `json:"handlers,omitempty"`
}

func pluginRowFromRecord(pluginRecord *PluginRecord) (record.Plugin, error) {
	var repositoryID *string
	if !pluginRecord.Origin.Manual && pluginRecord.Origin.RepoID != "" {
		copied := pluginRecord.Origin.RepoID
		repositoryID = &copied
	}
	stored := storedDeclarations{Descriptor: pluginRecord.Descriptor, Homepage: pluginRecord.Homepage, Libraries: []storedLibrary{}}
	for _, library := range pluginRecord.Libraries {
		stored.Libraries = append(stored.Libraries, storedLibrary{ID: library.ID, Version: library.Version, Origin: library.Origin, Source: base64.StdEncoding.EncodeToString(library.Source)})
	}
	encoded, err := json.Marshal(stored)
	if err != nil {
		return record.Plugin{}, fmt.Errorf("encode plugin declarations: %w", err)
	}
	var declarations map[string]any
	if err := json.Unmarshal(encoded, &declarations); err != nil {
		return record.Plugin{}, fmt.Errorf("encode plugin declarations: %w", err)
	}
	owner, _, _ := strings.Cut(pluginRecord.ID, "/")
	return record.Plugin{
		ID:                 pluginRecord.ID,
		DisplayName:        pluginRecord.DisplayName,
		Author:             owner,
		Version:            pluginRecord.Version,
		PluginAPIVersion:   pluginRecord.PluginAPI,
		Description:        pluginRecord.Description,
		License:            pluginRecord.License,
		Unsafe:             pluginRecord.Unsafe,
		Disabled:           pluginRecord.Disabled,
		OriginRepositoryID: repositoryID,
		OriginPath:         pluginRecord.Origin.Path,
		OriginCommit:       pluginRecord.Origin.Commit,
		OriginManual:       pluginRecord.Origin.Manual,
		Declarations:       declarations,
		Source:             append([]byte{}, pluginRecord.Source...),
		InstalledAt:        pluginRecord.InstalledAt.UTC(),
		UpdatedAt:          pluginRecord.UpdatedAt.UTC(),
	}, nil
}

func pluginRecordFromRows(row record.Plugin, hostRows []record.PluginAllowHost) (*PluginRecord, error) {
	pluginRecord := &PluginRecord{
		ID:          row.ID,
		DisplayName: row.DisplayName,
		Version:     row.Version,
		PluginAPI:   row.PluginAPIVersion,
		Description: row.Description,
		License:     row.License,
		Unsafe:      row.Unsafe,
		Disabled:    row.Disabled,
		Source:      append([]byte{}, row.Source...),
		InstalledAt: row.InstalledAt.UTC(),
		UpdatedAt:   row.UpdatedAt.UTC(),
	}
	if row.OriginRepositoryID != nil {
		pluginRecord.Origin.RepoID = *row.OriginRepositoryID
	}
	pluginRecord.Origin.Path = row.OriginPath
	pluginRecord.Origin.Commit = row.OriginCommit
	pluginRecord.Origin.Manual = row.OriginManual
	hosts := make([]string, 0, len(hostRows))
	for _, host := range hostRows {
		hosts = append(hosts, host.Host)
	}
	sort.Strings(hosts)
	pluginRecord.AllowHosts = hosts
	encoded, err := json.Marshal(row.Declarations)
	if err != nil {
		return nil, fmt.Errorf("decode declarations of plugin %q: %w", row.ID, err)
	}
	var stored storedDeclarations
	if err := json.Unmarshal(encoded, &stored); err != nil {
		return nil, fmt.Errorf("decode declarations of plugin %q: %w", row.ID, err)
	}
	pluginRecord.Descriptor = stored.Descriptor
	pluginRecord.Homepage = stored.Homepage
	if stored.Descriptor == nil {
		for key := range stored.Handlers {
			pluginRecord.legacyTypeKeys = append(pluginRecord.legacyTypeKeys, key)
		}
		sort.Strings(pluginRecord.legacyTypeKeys)
	}
	for _, library := range stored.Libraries {
		source, err := base64.StdEncoding.DecodeString(library.Source)
		if err != nil {
			return nil, fmt.Errorf("decode library %q of plugin %q: %w", library.ID, row.ID, err)
		}
		pluginRecord.Libraries = append(pluginRecord.Libraries, Library{ID: library.ID, Version: library.Version, Origin: library.Origin, Source: source})
	}
	return pluginRecord, nil
}

func allowHostRowsFromRecord(pluginRecord *PluginRecord) []record.PluginAllowHost {
	rows := make([]record.PluginAllowHost, 0, len(pluginRecord.AllowHosts))
	for _, host := range pluginRecord.AllowHosts {
		rows = append(rows, record.PluginAllowHost{PluginID: pluginRecord.ID, Host: host})
	}
	return rows
}
