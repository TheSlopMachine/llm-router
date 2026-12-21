package pluginrepo

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// IndexFile is the path of the index in a repository checkout.
const IndexFile = "llm-router-plugins/index.json"

// ErrIndexTitle means a new index has no title.
var ErrIndexTitle = errors.New("the index needs a title")

// BuildIndex reads the plugins and libraries of a repository checkout and
// returns its index.json. An empty title or description keeps the value of
// the current index. Plugins listed in the current index keep their order;
// new ones follow by file name.
func BuildIndex(root, title, description string) ([]byte, error) {
	current, err := readIndexFile(filepath.Join(root, filepath.FromSlash(IndexFile)))
	if err != nil {
		return nil, err
	}
	if title == "" {
		title = current.Title
	}
	if description == "" {
		description = current.Description
	}
	if title == "" {
		return nil, ErrIndexTitle
	}
	libraries, published, err := indexLibraries(filepath.Join(root, strings.TrimSuffix(libraryDirectory, "/")))
	if err != nil {
		return nil, err
	}
	plugins, err := indexPlugins(filepath.Join(root, "llm-router-plugins"), published)
	if err != nil {
		return nil, err
	}
	index := repositoryIndex{
		Title:       title,
		Description: description,
		Plugins:     keepOrder(current.Plugins, plugins),
		Libraries:   libraries,
	}
	body, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func readIndexFile(file string) (repositoryIndex, error) {
	var index repositoryIndex
	body, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return index, nil
	}
	if err != nil {
		return index, err
	}
	if err := json.Unmarshal(body, &index); err != nil {
		return index, fmt.Errorf("decode %s: %w", file, err)
	}
	return index, nil
}

// indexLibraries returns the library file names of a directory and the
// versions published per library id. A file is named after the last part of
// the library id, with an optional "@version" suffix.
func indexLibraries(directory string) ([]string, map[string][]luaplugin.SemVer, error) {
	names := []string{}
	published := map[string][]luaplugin.SemVer{}
	files, err := repositoryLuaFiles(directory)
	if errors.Is(err, os.ErrNotExist) {
		return names, published, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for _, name := range files {
		source, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			return nil, nil, err
		}
		manifest, err := luaplugin.ReadLibraryManifest(source)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		version, err := luaplugin.ParseSemVer(manifest.Version)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		base := path.Base(manifest.ID)
		if name != base+".lua" && name != base+"@"+version.String()+".lua" {
			return nil, nil, fmt.Errorf("%s: library %s %s must be named %s.lua or %s@%s.lua", name, manifest.ID, version, base, base, version)
		}
		for _, existing := range published[manifest.ID] {
			if existing.Compare(version) == 0 {
				return nil, nil, fmt.Errorf("%s: library %s %s is published twice", name, manifest.ID, version)
			}
		}
		published[manifest.ID] = append(published[manifest.ID], version)
		names = append(names, name)
	}
	return names, published, nil
}

// indexPlugins returns the plugin file names of a directory. Every library
// range a plugin declares must match a published library version.
func indexPlugins(directory string, published map[string][]luaplugin.SemVer) ([]string, error) {
	files, err := repositoryLuaFiles(directory)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, name := range files {
		source, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			return nil, err
		}
		if _, err := luaplugin.ReadLibraryManifest(source); err == nil {
			return nil, fmt.Errorf("%s: libraries belong in %s", name, libraryDirectory)
		}
		manifest, err := luaplugin.ParseManifest(source)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for id, text := range manifest.Libraries {
			versionRange, err := luaplugin.ParseVersionRange(text)
			if err != nil {
				return nil, fmt.Errorf("%s: library %s: %w", name, id, err)
			}
			if !anyContained(versionRange, published[id]) {
				return nil, fmt.Errorf("%s: no published version of library %s matches %s", name, id, text)
			}
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no plugins in %s", directory)
	}
	return names, nil
}

func anyContained(versionRange luaplugin.VersionRange, versions []luaplugin.SemVer) bool {
	for _, version := range versions {
		if versionRange.Contains(version) {
			return true
		}
	}
	return false
}

// repositoryLuaFiles lists the .lua file names of a directory except tests.
func repositoryLuaFiles(directory string) ([]string, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".lua") || strings.HasSuffix(name, ".test.lua") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// keepOrder returns names in the order of previous, then the new names.
func keepOrder(previous, names []string) []string {
	present := map[string]bool{}
	for _, name := range names {
		present[name] = true
	}
	ordered := []string{}
	for _, name := range previous {
		if present[name] {
			ordered = append(ordered, name)
			delete(present, name)
		}
	}
	for _, name := range names {
		if present[name] {
			ordered = append(ordered, name)
		}
	}
	return ordered
}
