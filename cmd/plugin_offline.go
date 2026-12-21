package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/i18n"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
	"github.com/TheSlopMachine/llm-router/internal/services/plugintest"
)

// testFile is the test file of a plugin file.
func testFile(plugin string) string {
	return strings.TrimSuffix(plugin, ".lua") + ".test.lua"
}

func localLibraries(files []libraryFile) []luaplugin.Library {
	libraries := make([]luaplugin.Library, 0, len(files))
	for _, file := range files {
		libraries = append(libraries, luaplugin.Library{Source: file.source, Origin: "local file " + file.name})
	}
	return libraries
}

// cachedLibraryResolver resolves the libraries a plugin's directory lacks
// from the store repositories the router has cached. The cache is read once,
// on first use.
func cachedLibraryResolver(cachePath string) luaplugin.LibraryResolver {
	load := sync.OnceValues(func() ([]luaplugin.Library, error) {
		database, err := db.OpenCacheReadOnly(cachePath)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		defer database.Release()
		return pluginrepo.CachedLibraries(context.Background(), database.Cache)
	})
	return func(_ context.Context, _ luaplugin.PluginOrigin, id string, versionRange luaplugin.VersionRange) (luaplugin.Library, error) {
		libraries, err := load()
		if err != nil {
			return luaplugin.Library{}, err
		}
		return pluginrepo.BestLibrary(libraries, id, versionRange)
	}
}

// runPluginCheck runs the dry-run of each plugin offline, with the
// libraries an install would send.
func runPluginCheck(command *cobra.Command, arguments []string) error {
	files, err := pluginSources(arguments)
	if err != nil {
		return err
	}
	output := command.OutOrStdout()
	finder := &libraryFinder{byDirectory: map[string][]libraryFile{}}
	service := luaplugin.NewOffline(nil, nil)
	applicationConfig, err := routerConfig(command)
	if err != nil {
		return err
	}
	service.SetLibraryResolver(cachedLibraryResolver(applicationConfig.CachePath))
	failed := 0
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		libraries, err := finder.find(file)
		if err != nil {
			return err
		}
		manifest, err := luaplugin.ParseManifest(source)
		if err == nil {
			_, err = service.Describe(command.Context(), source, luaplugin.PluginOrigin{Manual: true}, localLibraries(libraries))
		}
		if err != nil {
			failed++
			fmt.Fprintln(output, i18n.T("plugin.check.fail", file, err.Error()))
			continue
		}
		fmt.Fprintln(output, i18n.T("plugin.check.pass", file, manifest.ID, manifest.Version))
	}
	if failed > 0 {
		return errors.New(i18n.T("plugin.check.failed", failed))
	}
	return nil
}

// runPluginTest runs the .test.lua file beside each plugin. Plugins of a
// directory without a test file are listed and skipped; a plugin file
// named directly must have one.
func runPluginTest(command *cobra.Command, arguments []string) error {
	files, err := pluginSources(arguments)
	if err != nil {
		return err
	}
	named := map[string]bool{}
	for _, argument := range arguments {
		named[filepath.Clean(argument)] = true
	}
	output := command.OutOrStdout()
	finder := &libraryFinder{byDirectory: map[string][]libraryFile{}}
	passed, failed, untested := 0, 0, 0
	for _, file := range files {
		tests, err := os.ReadFile(testFile(file))
		if errors.Is(err, os.ErrNotExist) && !named[filepath.Clean(file)] {
			untested++
			fmt.Fprintln(output, i18n.T("plugin.test.none", file))
			continue
		}
		if err != nil {
			return err
		}
		source, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		libraries, err := finder.find(file)
		if err != nil {
			return err
		}
		report, err := plugintest.Run(command.Context(), plugintest.Options{
			Source: source, Tests: tests, TestName: filepath.Base(testFile(file)),
			Libraries: localLibraries(libraries), Filter: pluginOptions.run,
		})
		if errors.Is(err, plugintest.ErrNoCases) {
			fmt.Fprintln(output, i18n.T("plugin.test.noCases", file))
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		for _, result := range report.Cases {
			duration := result.Duration.Round(time.Millisecond)
			if result.Failure == "" {
				passed++
				fmt.Fprintln(output, i18n.T("plugin.test.pass", filepath.Base(file), result.Name, duration))
				continue
			}
			failed++
			fmt.Fprintln(output, i18n.T("plugin.test.fail", filepath.Base(file), result.Name, duration))
			fmt.Fprintln(output, "    "+strings.ReplaceAll(result.Failure, "\n", "\n    "))
		}
	}
	fmt.Fprintln(output, i18n.T("plugin.test.summary", passed, failed, untested))
	if failed > 0 {
		return errors.New(i18n.T("plugin.test.failed", failed))
	}
	return nil
}

// runPluginStubs writes the LuaLS definition files of the plugin API.
func runPluginStubs(command *cobra.Command, arguments []string) error {
	directory := arguments[0]
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	files := spec.Stubs()
	for name, source := range files {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(source), 0o644); err != nil {
			return err
		}
	}
	fmt.Fprintln(command.OutOrStdout(), i18n.T("plugin.stubs.written", len(files), directory))
	return nil
}
