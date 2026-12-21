package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/TheSlopMachine/llm-router/internal/i18n"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
)

// pluginClientTimeout bounds one admin listener call. An install runs the
// plugin's dry-run, migrations and start hooks.
const pluginClientTimeout = 2 * time.Minute

var pluginOptions struct {
	yes         bool
	force       bool
	asJSON      bool
	title       string
	description string
	run         string
}

func newPluginCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "plugin",
		Short: i18n.T("plugin.short"),
		Long:  i18n.T("plugin.long"),
	}
	install := &cobra.Command{
		Use:   "install <file or directory>...",
		Short: i18n.T("plugin.install.short"),
		Long:  i18n.T("plugin.install.long"),
		Example: `  llm-router plugin install groq.lua
  llm-router plugin install ../llm-router-store/llm-router-plugins --yes`,
		Args: cobra.MinimumNArgs(1),
		RunE: runPluginInstall,
	}
	install.Flags().BoolVarP(&pluginOptions.yes, "yes", "y", false, i18n.T("plugin.flag.yes"))
	install.Flags().BoolVar(&pluginOptions.force, "force", false, i18n.T("plugin.flag.force"))
	list := &cobra.Command{
		Use:   "list",
		Short: i18n.T("plugin.list.short"),
		Args:  cobra.NoArgs,
		RunE:  runPluginList,
	}
	list.Flags().BoolVar(&pluginOptions.asJSON, "json", false, i18n.T("plugin.flag.json"))
	index := &cobra.Command{
		Use:     "index <repository directory>",
		Short:   i18n.T("plugin.index.short"),
		Long:    i18n.T("plugin.index.long"),
		Example: `  llm-router plugin index ../llm-router-store`,
		Args:    cobra.ExactArgs(1),
		RunE:    runPluginIndex,
	}
	index.Flags().StringVar(&pluginOptions.title, "title", "", i18n.T("plugin.flag.title"))
	index.Flags().StringVar(&pluginOptions.description, "description", "", i18n.T("plugin.flag.description"))
	test := &cobra.Command{
		Use:   "test <file or directory>...",
		Short: i18n.T("plugin.test.short"),
		Long:  i18n.T("plugin.test.long"),
		Example: `  llm-router plugin test groq.lua
  llm-router plugin test ../llm-router-store/llm-router-plugins --run "rate limit"`,
		Args: cobra.MinimumNArgs(1),
		RunE: runPluginTest,
	}
	test.Flags().StringVar(&pluginOptions.run, "run", "", i18n.T("plugin.flag.run"))
	check := &cobra.Command{
		Use:     "check <file or directory>...",
		Short:   i18n.T("plugin.check.short"),
		Long:    i18n.T("plugin.check.long"),
		Example: `  llm-router plugin check groq.lua`,
		Args:    cobra.MinimumNArgs(1),
		RunE:    runPluginCheck,
	}
	command.AddCommand(install, list, check, test, index)
	return command
}

func runPluginIndex(command *cobra.Command, arguments []string) error {
	body, err := pluginrepo.BuildIndex(arguments[0], pluginOptions.title, pluginOptions.description)
	if errors.Is(err, pluginrepo.ErrIndexTitle) {
		return errors.New(i18n.T("plugin.index.title"))
	}
	if err != nil {
		return err
	}
	file := filepath.Join(arguments[0], filepath.FromSlash(pluginrepo.IndexFile))
	if err := os.WriteFile(file, body, 0o644); err != nil {
		return err
	}
	fmt.Fprintln(command.OutOrStdout(), i18n.T("plugin.index.written", file))
	return nil
}

// adminClient calls the running router through its loopback admin listener.
type adminClient struct {
	base   string
	client *http.Client
}

func newAdminClient(command *cobra.Command) (*adminClient, error) {
	applicationConfig, err := routerConfig(command)
	if err != nil {
		return nil, err
	}
	if applicationConfig.AdminAddr == "" {
		return nil, errors.New(i18n.T("plugin.noAdmin"))
	}
	client := &adminClient{base: "http://" + applicationConfig.AdminAddr, client: &http.Client{Timeout: pluginClientTimeout}}
	if _, err := client.call(http.MethodGet, "/api/llm-router/status", nil, nil); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("plugin.notRunning", applicationConfig.AdminAddr), err)
	}
	return client, nil
}

// adminError is a failed admin listener call with the router's message.
type adminError struct {
	Status  int
	Code    string
	Message string
}

func (e *adminError) Error() string {
	return fmt.Sprintf("http %d: %s", e.Status, e.Message)
}

func (client *adminClient) call(method, path string, body []byte, output any) (int, error) {
	return client.send(method, path, body, "application/octet-stream", output)
}

func (client *adminClient) send(method, path string, body []byte, contentType string, output any) (int, error) {
	request, err := http.NewRequest(method, client.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	if body != nil {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := client.client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return response.StatusCode, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var failure struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if json.Unmarshal(raw, &failure) != nil || failure.Error == "" {
			failure.Error = strings.TrimSpace(string(raw))
		}
		return response.StatusCode, &adminError{Status: response.StatusCode, Code: failure.Code, Message: failure.Error}
	}
	if output != nil {
		if err := json.Unmarshal(raw, output); err != nil {
			return response.StatusCode, fmt.Errorf("decode response: %w", err)
		}
	}
	return response.StatusCode, nil
}

// pluginPreviewView is what the router reads from a source.
type pluginPreviewView struct {
	ID          string            `json:"id"`
	DisplayName string            `json:"display_name"`
	Version     string            `json:"version"`
	PluginAPI   string            `json:"plugin_api_version"`
	TypeKeys    []string          `json:"type_keys"`
	Libraries   []libraryLockView `json:"libraries"`
	Permissions struct {
		Hosts     []string          `json:"hosts"`
		Unsafe    bool              `json:"unsafe"`
		Libraries map[string]string `json:"libraries"`
		Digest    string            `json:"digest"`
		Docker    *struct {
			Images map[string]string `json:"images"`
		} `json:"docker"`
	} `json:"permissions"`
	Widens    bool `json:"widens"`
	Downgrade bool `json:"downgrade"`
}

// installedPluginView is one row of the plugin list.
type installedPluginView struct {
	ID            string            `json:"id"`
	DisplayName   string            `json:"display_name"`
	Version       string            `json:"version"`
	PluginAPI     string            `json:"plugin_api_version"`
	TypeKeys      []string          `json:"type_keys"`
	SourceDigest  string            `json:"source_digest"`
	Libraries     []libraryLockView `json:"libraries"`
	Disabled      bool              `json:"disabled"`
	Compatibility struct {
		Compatible bool   `json:"compatible"`
		Reason     string `json:"reason"`
	} `json:"compatibility"`
}

// libraryLockView is one locked library: an install with the same plugin
// source and the same locks changes nothing.
type libraryLockView struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
}

func sameLibraries(installed, previewed []libraryLockView) bool {
	if len(installed) != len(previewed) {
		return false
	}
	locked := map[libraryLockView]bool{}
	for _, lock := range installed {
		locked[lock] = true
	}
	for _, lock := range previewed {
		if !locked[lock] {
			return false
		}
	}
	return true
}

// libraryFile is a local library the router may lock instead of a
// repository version.
type libraryFile struct {
	name   string
	source []byte
}

func isLibrary(source []byte) bool {
	_, err := luaplugin.ReadLibraryManifest(source)
	return err == nil
}

// luaFiles lists the .lua files of a directory except tests.
func luaFiles(directory string) ([]string, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".lua") || strings.HasSuffix(name, ".test.lua") {
			continue
		}
		found = append(found, filepath.Join(directory, name))
	}
	sort.Strings(found)
	return found, nil
}

// libraryFinder collects the local libraries of a plugin file: the
// libraries in its directory and, in the store layout, in the
// llm-router-libraries directory beside it.
type libraryFinder struct {
	byDirectory map[string][]libraryFile
}

func (finder *libraryFinder) find(file string) ([]libraryFile, error) {
	directory := filepath.Dir(file)
	var result []libraryFile
	for _, candidate := range []string{directory, filepath.Join(directory, "..", "llm-router-libraries")} {
		libraries, err := finder.directory(candidate)
		if err != nil {
			return nil, err
		}
		result = append(result, libraries...)
	}
	return result, nil
}

func (finder *libraryFinder) directory(directory string) ([]libraryFile, error) {
	if libraries, ok := finder.byDirectory[directory]; ok {
		return libraries, nil
	}
	files, err := luaFiles(directory)
	if errors.Is(err, os.ErrNotExist) {
		finder.byDirectory[directory] = nil
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var libraries []libraryFile
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		if isLibrary(source) {
			libraries = append(libraries, libraryFile{name: filepath.Base(file), source: source})
		}
	}
	finder.byDirectory[directory] = libraries
	return libraries, nil
}

// uploadBody is the plugin source alone, or multipart/form-data with the
// source and its local libraries.
func uploadBody(source []byte, libraries []libraryFile) ([]byte, string, error) {
	if len(libraries) == 0 {
		return source, "application/octet-stream", nil
	}
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	part, err := writer.CreateFormFile("source", "plugin.lua")
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(source); err != nil {
		return nil, "", err
	}
	for _, library := range libraries {
		part, err := writer.CreateFormFile("library", library.name)
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write(library.source); err != nil {
			return nil, "", err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return buffer.Bytes(), writer.FormDataContentType(), nil
}

// pluginSources lists the plugin files of the arguments: files as given,
// directories by their .lua files except tests and libraries.
func pluginSources(arguments []string) ([]string, error) {
	var files []string
	for _, argument := range arguments {
		information, err := os.Stat(argument)
		if err != nil {
			return nil, err
		}
		if !information.IsDir() {
			files = append(files, argument)
			continue
		}
		candidates, err := luaFiles(argument)
		if err != nil {
			return nil, err
		}
		var found []string
		for _, candidate := range candidates {
			source, err := os.ReadFile(candidate)
			if err != nil {
				return nil, err
			}
			if !isLibrary(source) {
				found = append(found, candidate)
			}
		}
		if len(found) == 0 {
			return nil, errors.New(i18n.T("plugin.emptyDirectory", argument))
		}
		files = append(files, found...)
	}
	return files, nil
}

func runPluginInstall(command *cobra.Command, arguments []string) error {
	files, err := pluginSources(arguments)
	if err != nil {
		return err
	}
	client, err := newAdminClient(command)
	if err != nil {
		return err
	}
	var installed []installedPluginView
	if _, err := client.call(http.MethodGet, "/api/llm-router/dashboard/plugins", nil, &installed); err != nil {
		return err
	}
	current := map[string]installedPluginView{}
	for _, plugin := range installed {
		current[plugin.ID] = plugin
	}
	reader := bufio.NewReader(os.Stdin)
	finder := &libraryFinder{byDirectory: map[string][]libraryFile{}}
	installedCount, currentCount := 0, 0
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		libraries, err := finder.find(file)
		if err != nil {
			return err
		}
		body, contentType, err := uploadBody(source, libraries)
		if err != nil {
			return err
		}
		var preview pluginPreviewView
		if _, err := client.send(http.MethodPost, "/api/llm-router/dashboard/plugins/preview-file", body, contentType, &preview); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if existing, ok := current[preview.ID]; ok && existing.SourceDigest == luaplugin.SourceDigest(source) && sameLibraries(existing.Libraries, preview.Libraries) {
			currentCount++
			fmt.Println(i18n.T("plugin.current", preview.ID, preview.Version))
			continue
		}
		if preview.Downgrade && !pluginOptions.force {
			return errors.New(i18n.T("plugin.downgrade", preview.ID, current[preview.ID].Version, preview.Version))
		}
		if !pluginOptions.yes {
			printApproval(preview)
			if !isTerminal() {
				return errors.New(i18n.T("plugin.needsYes"))
			}
			fmt.Print(i18n.T("plugin.confirm"))
			answer, err := reader.ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if !strings.EqualFold(strings.TrimSpace(answer), "y") && !strings.EqualFold(strings.TrimSpace(answer), "yes") {
				fmt.Println(i18n.T("plugin.skipped", preview.ID))
				continue
			}
		}
		query := url.Values{"permissions_digest": {preview.Permissions.Digest}}
		if pluginOptions.force {
			query.Set("force", "true")
		}
		if _, err := client.send(http.MethodPost, "/api/llm-router/dashboard/plugins/install-file?"+query.Encode(), body, contentType, nil); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		installedCount++
		fmt.Println(i18n.T("plugin.installed", preview.ID, preview.Version))
	}
	fmt.Println(i18n.T("plugin.summary", installedCount, currentCount))
	return nil
}

// printApproval shows what the operator approves: hosts, Docker images and
// libraries.
func printApproval(preview pluginPreviewView) {
	fmt.Println(i18n.T("plugin.approval", preview.ID, preview.Version, preview.PluginAPI))
	fmt.Println("  " + i18n.T("plugin.hosts", strings.Join(preview.Permissions.Hosts, ", ")))
	if preview.Permissions.Unsafe {
		fmt.Println("  " + i18n.T("plugin.unsafe"))
	}
	if preview.Permissions.Docker != nil {
		images := make([]string, 0, len(preview.Permissions.Docker.Images))
		for name, image := range preview.Permissions.Docker.Images {
			images = append(images, name+"="+image)
		}
		sort.Strings(images)
		fmt.Println("  " + i18n.T("plugin.docker", strings.Join(images, ", ")))
	}
	if len(preview.Permissions.Libraries) > 0 {
		libraries := make([]string, 0, len(preview.Permissions.Libraries))
		for id, version := range preview.Permissions.Libraries {
			libraries = append(libraries, id+"@"+version)
		}
		sort.Strings(libraries)
		fmt.Println("  " + i18n.T("plugin.libraries", strings.Join(libraries, ", ")))
	}
	if preview.Widens {
		fmt.Println("  " + i18n.T("plugin.widens"))
	}
}

func runPluginList(command *cobra.Command, _ []string) error {
	client, err := newAdminClient(command)
	if err != nil {
		return err
	}
	var installed []installedPluginView
	if _, err := client.call(http.MethodGet, "/api/llm-router/dashboard/plugins", nil, &installed); err != nil {
		return err
	}
	if pluginOptions.asJSON {
		encoder := json.NewEncoder(os.Stdout)
		for _, plugin := range installed {
			if err := encoder.Encode(plugin); err != nil {
				return err
			}
		}
		return nil
	}
	for _, plugin := range installed {
		state := i18n.T("plugin.state.active")
		switch {
		case plugin.Disabled:
			state = i18n.T("plugin.state.disabled")
		case !plugin.Compatibility.Compatible:
			state = i18n.T("plugin.state.incompatible")
		}
		fmt.Printf("%-44s %-8s api %-6s %-12s %s\n", plugin.ID, plugin.Version, plugin.PluginAPI, state, strings.Join(plugin.TypeKeys, ","))
	}
	return nil
}
