package luaplugin

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// PluginAPIVersion is the plugin API contract served by this router.
var PluginAPIVersion = SemVer{Major: 3, Minor: 0, Patch: 0}

func normalizeLegacyIDPart(value string) string {
	var builder strings.Builder
	dash := false
	for _, character := range strings.ToLower(strings.TrimSpace(value)) {
		if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') {
			builder.WriteRune(character)
			dash = false
			continue
		}
		if !dash {
			builder.WriteRune('-')
			dash = true
		}
	}
	part := strings.Trim(builder.String(), "-")
	if len(part) > 64 {
		part = strings.TrimRight(part[:64], "-")
	}
	return part
}

// NormalizeLegacyID converts a pre-API-3 plugin id into a lowercase API 3
// candidate id for matching installed plugins or store manifests.
// Gen 2 ("Author/Plugin-Name") normalizes both segments; Gen 1
// ("manual/Author/Plugin-Name" or "<repo>/Author/basename") normalizes the
// last two segments. Empty string means id cannot be normalized.
func NormalizeLegacyID(id string) string {
	parts := strings.Split(id, "/")
	if len(parts) < 2 {
		return ""
	}
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			return ""
		}
	}
	owner := normalizeLegacyIDPart(parts[len(parts)-2])
	name := normalizeLegacyIDPart(parts[len(parts)-1])
	if owner == "" || name == "" {
		return ""
	}
	return owner + "/" + name
}

// SemVer is a MAJOR.MINOR.PATCH version.
type SemVer struct {
	Major int
	Minor int
	Patch int
}

// String renders MAJOR.MINOR.PATCH.
func (v SemVer) String() string {
	return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
}

// Compare returns -1, 0 or 1 when v is older, equal or newer than other.
func (v SemVer) Compare(other SemVer) int {
	for _, pair := range [][2]int{{v.Major, other.Major}, {v.Minor, other.Minor}, {v.Patch, other.Patch}} {
		if pair[0] < pair[1] {
			return -1
		}
		if pair[0] > pair[1] {
			return 1
		}
	}
	return 0
}

// ParseSemVer parses MAJOR.MINOR[.PATCH]. A missing patch means 0. Leading
// zeros and other characters are rejected.
func ParseSemVer(text string) (SemVer, error) {
	parts := strings.Split(strings.TrimSpace(text), ".")
	if len(parts) < 2 || len(parts) > 3 {
		return SemVer{}, fmt.Errorf("expected MAJOR.MINOR[.PATCH], got %q", text)
	}
	if len(parts) == 2 {
		parts = append(parts, "0")
	}
	numbers := make([]int, 3)
	for i, part := range parts {
		if part == "" || len(part) > 1 && part[0] == '0' {
			return SemVer{}, fmt.Errorf("invalid version part %q in %q", part, text)
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return SemVer{}, fmt.Errorf("invalid version part %q in %q", part, text)
			}
		}
		number, err := strconv.Atoi(part)
		if err != nil {
			return SemVer{}, fmt.Errorf("invalid version part %q in %q", part, text)
		}
		numbers[i] = number
	}
	return SemVer{Major: numbers[0], Minor: numbers[1], Patch: numbers[2]}, nil
}

// CompareVersions compares two MAJOR.MINOR[.PATCH] versions.
func CompareVersions(a, b string) (int, error) {
	first, err := ParseSemVer(a)
	if err != nil {
		return 0, err
	}
	second, err := ParseSemVer(b)
	if err != nil {
		return 0, err
	}
	return first.Compare(second), nil
}

// APICompatError reports a plugin API mismatch. Reason is "too_new" or
// "too_old" for the dashboard.
type APICompatError struct {
	Reason    string
	RouterAPI SemVer
	PluginAPI SemVer
}

func (e *APICompatError) Error() string {
	if e.Reason == "too_new" {
		return fmt.Sprintf("plugin API %s is newer than router API %s: update the router", e.PluginAPI, e.RouterAPI)
	}
	return fmt.Sprintf("plugin API %s is older than router API %s: update the plugin", e.PluginAPI, e.RouterAPI)
}

// CheckAPI compares a declared API version with the served one.
func CheckAPI(declared string) error {
	version, err := ParseSemVer(declared)
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}
	switch {
	case version.Major > PluginAPIVersion.Major,
		version.Major == PluginAPIVersion.Major && version.Minor > PluginAPIVersion.Minor:
		return &APICompatError{Reason: "too_new", RouterAPI: PluginAPIVersion, PluginAPI: version}
	case version.Major < PluginAPIVersion.Major:
		return &APICompatError{Reason: "too_old", RouterAPI: PluginAPIVersion, PluginAPI: version}
	}
	return nil
}

// APICompatibility is the wire summary of CheckAPI.
type APICompatibility struct {
	Compatible bool   `json:"compatible"`
	Reason     string `json:"reason,omitempty"`
	PluginAPI  string `json:"plugin_api_version,omitempty"`
	RouterAPI  string `json:"router_api_version"`
}

// Compatibility evaluates CheckAPI into a wire summary.
func Compatibility(declared string) APICompatibility {
	result := APICompatibility{Compatible: true, PluginAPI: declared, RouterAPI: PluginAPIVersion.String()}
	err := CheckAPI(declared)
	if err == nil {
		return result
	}
	result.Compatible = false
	var compatError *APICompatError
	if errors.As(err, &compatError) {
		result.Reason = compatError.Reason
		return result
	}
	result.Reason = "invalid"
	return result
}

// versionComparator is one "<op><version>" term of a range.
type versionComparator struct {
	operator string
	version  SemVer
}

// VersionRange is a parsed library version range.
type VersionRange struct {
	text        string
	comparators []versionComparator
}

func (r VersionRange) String() string { return r.text }

// ParseVersionRange reads "1.3.0" (exact), "^1.3", "~2.0.1" or space
// separated comparisons such as ">=1.0 <3".
func ParseVersionRange(text string) (VersionRange, error) {
	trimmed := strings.TrimSpace(text)
	result := VersionRange{text: trimmed}
	if trimmed == "" {
		return result, errors.New("empty version range")
	}
	switch trimmed[0] {
	case '^':
		base, err := ParseSemVer(trimmed[1:])
		if err != nil {
			return result, err
		}
		upper := SemVer{Major: base.Major + 1}
		if base.Major == 0 {
			upper = SemVer{Minor: base.Minor + 1}
		}
		result.comparators = []versionComparator{{">=", base}, {"<", upper}}
		return result, nil
	case '~':
		base, err := ParseSemVer(trimmed[1:])
		if err != nil {
			return result, err
		}
		result.comparators = []versionComparator{{">=", base}, {"<", SemVer{Major: base.Major, Minor: base.Minor + 1}}}
		return result, nil
	}
	for _, term := range strings.Fields(trimmed) {
		operator := "="
		for _, candidate := range []string{">=", "<=", ">", "<", "="} {
			if strings.HasPrefix(term, candidate) {
				operator = candidate
				term = term[len(candidate):]
				break
			}
		}
		version, err := ParseSemVer(term)
		if err != nil {
			return result, err
		}
		result.comparators = append(result.comparators, versionComparator{operator, version})
	}
	return result, nil
}

// Contains reports whether version satisfies the range.
func (r VersionRange) Contains(version SemVer) bool {
	for _, comparator := range r.comparators {
		order := version.Compare(comparator.version)
		var ok bool
		switch comparator.operator {
		case ">=":
			ok = order >= 0
		case "<=":
			ok = order <= 0
		case ">":
			ok = order > 0
		case "<":
			ok = order < 0
		default:
			ok = order == 0
		}
		if !ok {
			return false
		}
	}
	return true
}
