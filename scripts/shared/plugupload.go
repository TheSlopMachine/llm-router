package shared

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// uploadClient bounds one plugin upload attempt, sequential calls only.
var uploadClient = &http.Client{Timeout: 120 * time.Second}

// LibraryLockView is one locked library: an install with the same plugin
// source and the same locks changes nothing.
type LibraryLockView struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// PluginRow is one installed plugin record: ID, version, claimed type keys.
type PluginRow struct {
	ID           string            `json:"id"`
	Author       string            `json:"author"`
	DisplayName  string            `json:"display_name"`
	Version      string            `json:"version"`
	PluginAPI    string            `json:"plugin_api_version"`
	TypeKeys     []string          `json:"type_keys"`
	SourceDigest string            `json:"source_digest"`
	Libraries    []LibraryLockView `json:"libraries"`
}

// AdminBaseURL builds the admin listener URL. The admin listener binds
// loopback regardless of HOST, so this never uses HOST.
func AdminBaseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%s", Getenv("ADMIN_PORT", DevAdminPort))
}

// DefaultStoreDir is the sibling plugin store checkout, relative to the
// repository root.
func DefaultStoreDir() string { return "../llm-router-store/llm-router-plugins" }

// RootPath resolves a path a make variable gives against the repository
// root, where make runs. Absolute paths stay.
func RootPath(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	root, err := RootDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, path), nil
}

// WaitReady polls status until the backend listens or 120 seconds pass.
func WaitReady(web string) error {
	return WaitReadyTimeout(web, 120*time.Second)
}

// WaitReadyTimeout polls status until the backend listens or timeout
// passes.
func WaitReadyTimeout(web string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		statusCode, _, err := uploadJSON("GET", web+"/api/llm-router/status", nil)
		if err == nil && statusCode == 200 {
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("backend not ready: %w", err)
			}
			return fmt.Errorf("backend not ready: status %d", statusCode)
		}
		time.Sleep(2 * time.Second)
	}
}

// PluginPreview is what the router reads from a plugin source without
// installing it. The manifest is Lua, so only the router parses it.
type PluginPreview struct {
	ID          string            `json:"id"`
	DisplayName string            `json:"display_name"`
	Version     string            `json:"version"`
	PluginAPI   string            `json:"plugin_api_version"`
	TypeKeys    []string          `json:"type_keys"`
	Libraries   []LibraryLockView `json:"libraries"`
	Permissions struct {
		Digest string `json:"digest"`
	} `json:"permissions"`
}

// PluginUpload is a plugin source with the library files the router may
// lock instead of a repository version.
type PluginUpload struct {
	Source    []byte
	Libraries []LibraryFile
}

// LibraryFile is one local library file.
type LibraryFile struct {
	Name   string
	Source []byte
}

// LoadPluginUpload reads a plugin file and, in the store layout, every
// library in the llm-router-libraries directory beside its directory.
func LoadPluginUpload(path string) (PluginUpload, error) {
	source, err := os.ReadFile(path)
	if err != nil {
		return PluginUpload{}, fmt.Errorf("plugin source %q: %w", path, err)
	}
	upload := PluginUpload{Source: source}
	directory := filepath.Join(filepath.Dir(path), "..", "llm-router-libraries")
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return upload, nil
	}
	if err != nil {
		return upload, fmt.Errorf("library directory %q: %w", directory, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".lua") || strings.HasSuffix(name, ".test.lua") {
			continue
		}
		library, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			return upload, fmt.Errorf("library %q: %w", name, err)
		}
		upload.Libraries = append(upload.Libraries, LibraryFile{Name: name, Source: library})
	}
	return upload, nil
}

// body is the source alone, or multipart/form-data with the source and
// its libraries.
func (upload PluginUpload) body() ([]byte, string, error) {
	if len(upload.Libraries) == 0 {
		return upload.Source, "application/octet-stream", nil
	}
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	part, err := writer.CreateFormFile("source", "plugin.lua")
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(upload.Source); err != nil {
		return nil, "", err
	}
	for _, library := range upload.Libraries {
		part, err := writer.CreateFormFile("library", library.Name)
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write(library.Source); err != nil {
			return nil, "", err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return buffer.Bytes(), writer.FormDataContentType(), nil
}

// PreviewPlugin asks the router to read a plugin source.
func PreviewPlugin(web string, upload PluginUpload) (PluginPreview, error) {
	var preview PluginPreview
	statusCode, raw, err := uploadPlugin(web+"/api/llm-router/dashboard/plugins/preview-file", upload)
	if err != nil {
		return preview, fmt.Errorf("preview plugin: %w", err)
	}
	if err := RequireUploadOK(statusCode, raw, &preview); err != nil {
		return preview, fmt.Errorf("preview plugin: %w", err)
	}
	return preview, nil
}

// ListPlugins returns installed plugin records.
func ListPlugins(web string) ([]PluginRow, error) {
	statusCode, raw, err := uploadJSON("GET", web+"/api/llm-router/dashboard/plugins", nil)
	if err != nil {
		return nil, fmt.Errorf("list plugins: %w", err)
	}
	var rows []PluginRow
	if err := RequireUploadOK(statusCode, raw, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// DeletePlugin removes one installed plugin.
func DeletePlugin(web, id string) error {
	// Record IDs contain slashes: encode like the dashboard
	// frontend does, the API matches single encoded segments.
	target := web + "/api/llm-router/dashboard/plugins/" + url.PathEscape(id)
	statusCode, raw, err := uploadJSON("DELETE", target, nil)
	if err != nil {
		return fmt.Errorf("delete plugin %s: %w", id, err)
	}
	if err := RequireUploadOK(statusCode, raw, nil); err != nil {
		return fmt.Errorf("delete plugin %s: %w", id, err)
	}
	return nil
}

func sourceDigest(source []byte) string {
	sum := sha256.Sum256(source)
	return hex.EncodeToString(sum[:])
}

func sameLibraries(installed, previewed []LibraryLockView) bool {
	if len(installed) != len(previewed) {
		return false
	}
	locked := map[[2]string]bool{}
	for _, lock := range installed {
		locked[[2]string{lock.ID, lock.SHA256}] = true
	}
	for _, lock := range previewed {
		if !locked[[2]string{lock.ID, lock.SHA256}] {
			return false
		}
	}
	return true
}

// InstallPlugin installs one plugin source, skipping the install only when the
// same plugin id is already installed with the same source digest and locked
// libraries. It returns the preview and whether an install ran. An install
// replaces the plugin of the same id in place, keeping its storage. Another
// plugin that holds one of the source's type keys is deleted first.
func InstallPlugin(web string, upload PluginUpload) (PluginPreview, bool, error) {
	preview, err := PreviewPlugin(web, upload)
	if err != nil {
		return preview, false, err
	}
	rows, err := ListPlugins(web)
	if err != nil {
		return preview, false, err
	}
	digest := sourceDigest(upload.Source)
	for _, plugin := range rows {
		if plugin.ID == preview.ID {
			if plugin.SourceDigest == digest && sameLibraries(plugin.Libraries, preview.Libraries) {
				return preview, false, nil
			}
			continue
		}
		for _, key := range plugin.TypeKeys {
			if slices.Contains(preview.TypeKeys, key) {
				if err := DeletePlugin(web, plugin.ID); err != nil {
					return preview, false, err
				}
				break
			}
		}
	}
	target := web + "/api/llm-router/dashboard/plugins/install-file?force=true&permissions_digest=" + url.QueryEscape(preview.Permissions.Digest)
	statusCode, raw, installError := uploadPlugin(target, upload)
	if installError != nil {
		return preview, false, fmt.Errorf("install plugin: %w", installError)
	}
	if err := RequireUploadOK(statusCode, raw, nil); err != nil {
		return preview, false, err
	}
	return preview, true, nil
}

// uploadJSON sends a JSON request and returns status plus body.
func uploadJSON(method, url string, body any) (int, []byte, error) {
	var bodyReader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		bodyReader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := uploadClient.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return 0, nil, err
	}
	return response.StatusCode, raw, nil
}

// uploadPlugin POSTs a plugin upload and returns status plus body.
func uploadPlugin(url string, upload PluginUpload) (int, []byte, error) {
	body, contentType, err := upload.body()
	if err != nil {
		return 0, nil, err
	}
	request, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", contentType)
	response, err := uploadClient.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return 0, nil, err
	}
	return response.StatusCode, raw, nil
}

// RequireUploadOK decodes a 2xx JSON body into output, else returns an error.
func RequireUploadOK(status int, raw []byte, output any) error {
	if status < 200 || status >= 300 {
		return fmt.Errorf("http %d: %s", status, strings.TrimSpace(string(raw)))
	}
	if output == nil {
		return nil
	}
	if err := json.Unmarshal(raw, output); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}
