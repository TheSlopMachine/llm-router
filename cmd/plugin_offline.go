package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/TheSlopMachine/llm-router/internal/i18n"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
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
