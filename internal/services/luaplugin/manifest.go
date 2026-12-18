package luaplugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
)

// SemVer is a semantic version (MAJOR.MINOR.PATCH) for plugin contracts and
// plugin versions.
type SemVer struct {
	Major int
	Minor int
	Patch int
}

// String renders MAJOR.MINOR.PATCH.
func (v SemVer) String() string {
	return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
}

// ParseSemVer parses MAJOR.MINOR[.PATCH] with an optional leading "v".
// Missing patch normalizes to 0. Leading zeroes and non-digit characters
// are rejected.
func ParseSemVer(text string) (SemVer, error) {
	trimmed := strings.TrimSpace(text)
	trimmed = strings.TrimPrefix(trimmed, "v")
	parts := strings.Split(trimmed, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return SemVer{}, fmt.Errorf("expected MAJOR.MINOR[.PATCH]")
	}
	if len(parts) == 2 {
		parts = append(parts, "0")
	}
	nums := make([]int, 3)
	for i, part := range parts {
		if part == "" {
			return SemVer{}, fmt.Errorf("invalid numeric component %q", part)
		}
		if len(part) > 1 && part[0] == '0' {
			return SemVer{}, fmt.Errorf("invalid numeric component %q: leading zeroes are not allowed", part)
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return SemVer{}, fmt.Errorf("invalid numeric component %q", part)
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return SemVer{}, fmt.Errorf("invalid numeric component %q", part)
		}
		nums[i] = n
	}
	return SemVer{Major: nums[0], Minor: nums[1], Patch: nums[2]}, nil
}

// PluginAPIVersion is the plugin API contract served by this router.
// Compatibility follows SemVer:
//   - Major: cuts off backward compatibility (plugin major must equal served major).
//   - Minor: allows backward compatibility (plugin minor must not exceed served minor).
//   - Patch: allows backward and forward compatibility (any patch under matching major.minor passes).
var PluginAPIVersion = SemVer{Major: 2, Minor: 4, Patch: 0}

// subdomainAllowHostAPI is the first contract that serves "*.domain"
// @allow_host values. Older routers accept the value but never match it, so
// a plugin that needs it must declare this contract.
var subdomainAllowHostAPI = SemVer{Major: 2, Minor: 1, Patch: 0}

// autoPoolPolicyAPI is the first contract that serves proxy.allow_auto_pool.
// Older routers reject unknown proxy table keys at install, so a plugin that
// declares it must target 2.2.0 or newer.
var autoPoolPolicyAPI = SemVer{Major: 2, Minor: 2, Patch: 0}

// chatLimitsAPI is the first contract that serves the streaming and
// max_messages model card fields. Older routers ignore them in
// get_model_infos and reject them in model_specs, so a plugin that sets
// them must target 2.3.0 or newer.
var chatLimitsAPI = SemVer{Major: 2, Minor: 3, Patch: 0}

// validateChatLimits fails when a card sets a negative message cap, or sets
// a chat limit while the plugin declares a contract older than
// chatLimitsAPI.
func validateChatLimits(pluginAPI string, cards []models.ModelInfo) error {
	limited := false
	for _, card := range cards {
		if card.MaxMessages < 0 {
			return fmt.Errorf("model %q: max_messages must not be negative", card.Name)
		}
		if card.Streaming != nil || card.MaxMessages != 0 {
			limited = true
		}
	}
	if !limited || pluginAPI == "" {
		return nil
	}
	declared, err := ParseSemVer(pluginAPI)
	if err != nil {
		return fmt.Errorf("invalid @plugin_api %q: %w", pluginAPI, err)
	}
	if declared.Major == chatLimitsAPI.Major && declared.Minor < chatLimitsAPI.Minor {
		return fmt.Errorf("model card fields streaming and max_messages need @plugin_api %s or newer", chatLimitsAPI)
	}
	return nil
}

// APICompatError reports a plugin API mismatch with a machine-readable
// Reason for the dashboard toast: "too_new", "too_old", "no_api_version".
type APICompatError struct {
	Reason    string
	RouterAPI SemVer
	PluginAPI SemVer
}

func (e *APICompatError) Error() string {
	switch e.Reason {
	case "no_api_version":
		return "missing required manifest tag \"@plugin_api\""
	case "too_new":
		return fmt.Sprintf("plugin API %s is newer than router API %s: update the router", e.PluginAPI.String(), e.RouterAPI.String())
	default:
		return fmt.Sprintf("plugin API %s is older than router API %s: reissue the plugin", e.PluginAPI.String(), e.RouterAPI.String())
	}
}

// Manifest is the parsed "--- @tag value" header of a plugin file.
type Manifest struct {
	Plugin      string
	Author      string
	Version     string
	PluginAPI   string
	Description string
	License     string
	AllowHosts  []string
	// Unsafe is true when the plugin requests a wildcard allow_host.
	Unsafe bool
	// RequiredAPIs lists the @require_api names: router APIs beyond the
	// base sandbox the plugin needs.
	RequiredAPIs []string
	// Docker holds the @docker.* directives; set only under
	// @require_api docker.
	Docker dockerhost.Directives
}

// RequiresAPI reports whether the manifest declares @require_api name.
func (manifest *Manifest) RequiresAPI(name string) bool {
	return slices.Contains(manifest.RequiredAPIs, name)
}

// knownAPIs are the @require_api values this router serves.
var knownAPIs = []string{dockerhost.API}

// ParseManifest parses the leading "---" header block. The header is the
// contiguous run of "---"-prefixed lines at the very start of the file.
func ParseManifest(source []byte) (*Manifest, error) {
	manifest := &Manifest{}
	seen := map[string]int{}
	allowHosts := []string{}
	unknownTag := ""
	var directiveError error

	text := strings.ReplaceAll(string(source), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	headerLen := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "---") {
			break
		}
		headerLen++
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "---"))
		if rest == "" {
			continue
		}
		if !strings.HasPrefix(rest, "@") {
			continue
		}
		space := strings.IndexAny(rest, " \t")
		var tag, value string
		if space == -1 {
			tag = rest
		} else {
			tag = rest[:space]
			value = strings.TrimSpace(rest[space+1:])
		}
		seen[tag]++
		switch tag {
		case "@plugin":
			manifest.Plugin = value
		case "@author":
			manifest.Author = value
		case "@version":
			manifest.Version = value
		case "@plugin_api":
			manifest.PluginAPI = value
		case "@description":
			manifest.Description = value
		case "@license":
			manifest.License = value
		case "@allow_host":
			if value != "" {
				allowHosts = append(allowHosts, value)
			}
		case "@require_api":
			if !slices.Contains(knownAPIs, value) {
				directiveError = errors.Join(directiveError, fmt.Errorf("unknown @require_api %q: this router serves %s", value, strings.Join(knownAPIs, ", ")))
			} else if manifest.RequiresAPI(value) {
				directiveError = errors.Join(directiveError, fmt.Errorf("duplicate @require_api %q", value))
			} else {
				manifest.RequiredAPIs = append(manifest.RequiredAPIs, value)
			}
		default:
			if name, isDocker := strings.CutPrefix(tag, "@docker."); isDocker {
				if err := manifest.Docker.Apply(name, value); err != nil {
					directiveError = errors.Join(directiveError, err)
				}
				continue
			}
			if unknownTag == "" {
				unknownTag = tag
			}
		}
	}
	if headerLen == 0 {
		return nil, fmt.Errorf("missing manifest header: file must start with \"--- @\" lines")
	}
	if unknownTag != "" {
		return nil, fmt.Errorf("unknown manifest tag %q", unknownTag)
	}
	for _, tag := range []string{"@plugin", "@author", "@version", "@plugin_api"} {
		if seen[tag] == 0 {
			return nil, fmt.Errorf("missing required manifest tag %q", tag)
		}
		if seen[tag] > 1 {
			return nil, fmt.Errorf("duplicate manifest tag %q", tag)
		}
	}
	if manifest.Plugin == "" {
		return nil, fmt.Errorf("manifest tag %q must not be empty", "@plugin")
	}
	if strings.Contains(manifest.Plugin, "/") {
		return nil, fmt.Errorf("manifest tag %q must not contain '/'", "@plugin")
	}
	if manifest.Author == "" {
		return nil, fmt.Errorf("manifest tag %q must not be empty", "@author")
	}
	if strings.Contains(manifest.Author, "/") {
		return nil, fmt.Errorf("manifest tag %q must not contain '/'", "@author")
	}
	if seen["@description"] > 1 || seen["@license"] > 1 {
		return nil, fmt.Errorf("duplicate single-value manifest tag")
	}
	if len(allowHosts) == 0 {
		return nil, fmt.Errorf("at least one @allow_host tag is required")
	}
	wildcard := false
	for _, h := range allowHosts {
		if h == "*" {
			wildcard = true
		}
	}
	if wildcard && len(allowHosts) > 1 {
		return nil, fmt.Errorf("@allow_host \"*\" must be the only value when used")
	}
	subdomainWildcard := false
	for _, h := range allowHosts {
		if err := netguard.ValidateAllowHost(h); err != nil {
			return nil, err
		}
		subdomainWildcard = subdomainWildcard || netguard.IsSubdomainWildcard(h)
	}
	manifest.AllowHosts = allowHosts
	manifest.Unsafe = wildcard
	if _, err := ParseSemVer(manifest.Version); err != nil {
		return nil, fmt.Errorf("invalid @version %q: %w", manifest.Version, err)
	}
	declared, err := ParseSemVer(manifest.PluginAPI)
	if err != nil {
		return nil, fmt.Errorf("invalid @plugin_api %q: %w", manifest.PluginAPI, err)
	}
	if subdomainWildcard && declared.Major == subdomainAllowHostAPI.Major && declared.Minor < subdomainAllowHostAPI.Minor {
		return nil, fmt.Errorf("@allow_host subdomain wildcards need @plugin_api %s or newer", subdomainAllowHostAPI)
	}
	if directiveError != nil {
		return nil, directiveError
	}
	if manifest.Docker.Declared() && !manifest.RequiresAPI(dockerhost.API) {
		return nil, fmt.Errorf("@docker.* tags need @require_api docker")
	}
	if manifest.RequiresAPI(dockerhost.API) {
		if err := manifest.Docker.Finish(); err != nil {
			return nil, err
		}
	}
	return manifest, nil
}

// Permissions are what the operator approves on install: the egress hosts
// and, under @require_api docker, the Docker directives. Digest identifies
// them.
type Permissions struct {
	AllowHosts []string               `json:"allow_hosts"`
	Unsafe     bool                   `json:"unsafe"`
	Docker     *dockerhost.Directives `json:"docker"`
	Digest     string                 `json:"digest"`
}

// Permissions returns the permissions the manifest requests.
func (manifest *Manifest) Permissions() Permissions {
	permissions := Permissions{AllowHosts: slices.Sorted(slices.Values(manifest.AllowHosts)), Unsafe: manifest.Unsafe}
	if manifest.RequiresAPI(dockerhost.API) {
		directives := manifest.Docker
		permissions.Docker = &directives
	}
	encoded, err := json.Marshal(permissions)
	if err != nil {
		// Permissions hold only strings, numbers and booleans: encoding cannot fail.
		panic(fmt.Sprintf("encode plugin permissions: %v", err))
	}
	sum := sha256.Sum256(encoded)
	permissions.Digest = hex.EncodeToString(sum[:])
	return permissions
}

// CheckApproval parses source and checks that it requests the permissions
// with the approved digest. Installs through the API approve nothing and
// skip the check.
func CheckApproval(source []byte, approved string) error {
	if approved == "" {
		return nil
	}
	manifest, err := ParseManifest(source)
	if err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	if manifest.Permissions().Digest != approved {
		return ErrPermissionsChanged
	}
	return nil
}

// DockerPolicy returns the Docker policy of a manifest, or false when it
// does not require the Docker API.
func (manifest *Manifest) DockerPolicy(pluginID string) (dockerhost.Policy, bool) {
	if !manifest.RequiresAPI(dockerhost.API) {
		return dockerhost.Policy{}, false
	}
	return dockerhost.Policy{PluginID: pluginID, Directives: manifest.Docker, AllowHosts: manifest.AllowHosts}, true
}

// APICompatibility describes whether a plugin's declared @plugin_api
// matches the contract served by this router.
type APICompatibility struct {
	Compatible bool   `json:"compatible"`
	Reason     string `json:"reason,omitempty"`
	PluginAPI  string `json:"plugin_api_version,omitempty"`
	RouterAPI  string `json:"router_api_version"`
}

// CheckPluginAPI compares the plugin @plugin_api against the served contract
// using SemVer:
//   - Major mismatch: > reports too_new, < reports too_old.
//   - Minor under matching major: > reports too_new, <= is compatible.
//   - Patch under matching major.minor: any patch is backward-forward compatible.
//   - Missing tag reports no_api_version.
func CheckPluginAPI(manifest *Manifest) error {
	if manifest == nil || manifest.PluginAPI == "" {
		return &APICompatError{Reason: "no_api_version", RouterAPI: PluginAPIVersion}
	}
	pluginAPI, err := ParseSemVer(manifest.PluginAPI)
	if err != nil {
		return fmt.Errorf("invalid @plugin_api %q: %w", manifest.PluginAPI, err)
	}
	switch {
	case pluginAPI.Major > PluginAPIVersion.Major,
		pluginAPI.Major == PluginAPIVersion.Major && pluginAPI.Minor > PluginAPIVersion.Minor:
		return &APICompatError{Reason: "too_new", RouterAPI: PluginAPIVersion, PluginAPI: pluginAPI}
	case pluginAPI.Major < PluginAPIVersion.Major:
		return &APICompatError{Reason: "too_old", RouterAPI: PluginAPIVersion, PluginAPI: pluginAPI}
	default:
		return nil
	}
}

// CheckManifestCompatibility evaluates CheckPluginAPI into a structured wire
// summary so dashboard endpoints and UI never match error strings.
func CheckManifestCompatibility(manifest *Manifest) APICompatibility {
	compatibility := APICompatibility{
		Compatible: true,
		RouterAPI:  PluginAPIVersion.String(),
	}
	if manifest != nil {
		compatibility.PluginAPI = manifest.PluginAPI
	}
	err := CheckPluginAPI(manifest)
	if err == nil {
		return compatibility
	}
	compatibility.Compatible = false
	var compatError *APICompatError
	if errors.As(err, &compatError) {
		compatibility.Reason = compatError.Reason
		if compatError.PluginAPI != (SemVer{}) {
			compatibility.PluginAPI = compatError.PluginAPI.String()
		}
		compatibility.RouterAPI = compatError.RouterAPI.String()
		return compatibility
	}
	compatibility.Reason = "invalid"
	return compatibility
}

// CompareVersions compares two MAJOR.MINOR[.PATCH] versions.
// Returns -1, 0 or 1 when a is older, equal or newer than b.
func CompareVersions(a, b string) (int, error) {
	first, err := ParseSemVer(a)
	if err != nil {
		return 0, fmt.Errorf("invalid version %q: %w", a, err)
	}
	second, err := ParseSemVer(b)
	if err != nil {
		return 0, fmt.Errorf("invalid version %q: %w", b, err)
	}
	switch {
	case first.Major != second.Major:
		if first.Major < second.Major {
			return -1, nil
		}
		return 1, nil
	case first.Minor != second.Minor:
		if first.Minor < second.Minor {
			return -1, nil
		}
		return 1, nil
	case first.Patch != second.Patch:
		if first.Patch < second.Patch {
			return -1, nil
		}
		return 1, nil
	default:
		return 0, nil
	}
}
