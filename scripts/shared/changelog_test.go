package shared

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	strictChangelogHeadingPattern  = regexp.MustCompile(`^## Done \((\d{4}-\d{2}-\d{2}), (v\d+\.\d+\.\d+)\)$`)
	relaxedChangelogHeadingPattern = regexp.MustCompile(`^## Done \((\d{4}-\d{2}-\d{2}), (v\d+\.\d+(?:\.\d+)?)\)$`)
)

type semanticVersion struct {
	major int
	minor int
	patch int
}

func (version semanticVersion) String() string {
	return fmt.Sprintf("v%d.%d.%d", version.major, version.minor, version.patch)
}

func parseSemanticVersion(raw string, allowShort bool) (semanticVersion, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "v") {
		return semanticVersion{}, fmt.Errorf("version %q must start with v", raw)
	}
	parts := strings.Split(strings.TrimPrefix(trimmed, "v"), ".")
	if len(parts) < 2 || len(parts) > 3 {
		return semanticVersion{}, fmt.Errorf("version %q must have 2 or 3 numeric segments", raw)
	}
	if len(parts) == 2 && !allowShort {
		return semanticVersion{}, fmt.Errorf("version %q must use vX.Y.Z format", raw)
	}

	numbers := [3]int{}
	for i, part := range parts {
		if part == "" {
			return semanticVersion{}, fmt.Errorf("version %q has empty segment", raw)
		}
		parsed, parseError := strconv.Atoi(part)
		if parseError != nil || parsed < 0 {
			return semanticVersion{}, fmt.Errorf("version %q has invalid segment %q", raw, part)
		}
		numbers[i] = parsed
	}
	return semanticVersion{
		major: numbers[0],
		minor: numbers[1],
		patch: numbers[2],
	}, nil
}

func nextAllowedVersions(base semanticVersion) [3]semanticVersion {
	return [3]semanticVersion{
		{major: base.major, minor: base.minor, patch: base.patch + 1},
		{major: base.major, minor: base.minor + 1, patch: 0},
		{major: base.major + 1, minor: 0, patch: 0},
	}
}

type changelogEntry struct {
	date        string
	version     semanticVersion
	bulletCount int
}

func parseTopChangelogEntries(content string, maxEntries int) ([]changelogEntry, error) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	var entries []changelogEntry
	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			if len(entries) >= maxEntries {
				break
			}
			var matches []string
			allowShort := false
			if len(entries) == 0 {
				matches = strictChangelogHeadingPattern.FindStringSubmatch(line)
			} else {
				matches = relaxedChangelogHeadingPattern.FindStringSubmatch(line)
				allowShort = true
			}
			if len(matches) != 3 {
				return nil, fmt.Errorf("invalid changelog heading %q", line)
			}
			dateText := matches[1]
			if _, dateError := time.Parse("2006-01-02", dateText); dateError != nil {
				return nil, fmt.Errorf("invalid changelog date %q in %q: %w", dateText, line, dateError)
			}
			version, versionError := parseSemanticVersion(matches[2], allowShort)
			if versionError != nil {
				return nil, fmt.Errorf("invalid changelog version in %q: %w", line, versionError)
			}
			entries = append(entries, changelogEntry{
				date:    dateText,
				version: version,
			})
			continue
		}

		if len(entries) > 0 && strings.HasPrefix(line, "- ") {
			entries[len(entries)-1].bulletCount++
		}
	}

	if len(entries) == 0 {
		return nil, fmt.Errorf("changelog has no ## Done entries")
	}
	if entries[0].bulletCount == 0 {
		return nil, fmt.Errorf("top changelog entry %s has zero bullet items", entries[0].version)
	}
	return entries, nil
}

func validateChangelogContent(content string, latestTag string) error {
	entries, parseError := parseTopChangelogEntries(content, 2)
	if parseError != nil {
		return parseError
	}

	trimmedTag := strings.TrimSpace(latestTag)
	if trimmedTag == "" {
		return nil
	}

	latestVersion, tagError := parseSemanticVersion(trimmedTag, true)
	if tagError != nil {
		return fmt.Errorf("invalid latest tag %q: %w", latestTag, tagError)
	}

	topVersion := entries[0].version
	if topVersion == latestVersion {
		return nil
	}

	allowed := nextAllowedVersions(latestVersion)
	isAllowedBump := false
	for _, candidate := range allowed {
		if topVersion == candidate {
			isAllowedBump = true
			break
		}
	}
	if !isAllowedBump {
		return fmt.Errorf(
			"top changelog version %s does not match latest tag %s (%s) or a valid next bump (%s, %s, %s)",
			topVersion,
			trimmedTag,
			latestVersion,
			allowed[0],
			allowed[1],
			allowed[2],
		)
	}

	if len(entries) < 2 || entries[1].version != latestVersion {
		return fmt.Errorf(
			"unreleased changelog entry %s must sit directly above latest tag %s (%s)",
			topVersion,
			trimmedTag,
			latestVersion,
		)
	}
	return nil
}

func latestVersionTag(rootDirectory string) (string, bool) {
	command := exec.Command("git", "-C", rootDirectory, "tag", "--list", "v*", "--sort=-v:refname")
	output, commandError := command.Output()
	if commandError != nil {
		return "", false
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(output), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			return trimmed, true
		}
	}
	return "", false
}

func TestChangelogValid(t *testing.T) {
	rootDirectory, rootError := RootDir()
	if rootError != nil {
		t.Fatalf("resolve repo root: %v", rootError)
	}

	changelogPath := filepath.Join(rootDirectory, "docs", "CHANGELOG.md")
	rawBytes, readError := os.ReadFile(changelogPath)
	if readError != nil {
		t.Fatalf("read %s: %v", changelogPath, readError)
	}

	latestTag, foundTag := latestVersionTag(rootDirectory)
	if !foundTag {
		t.Log("no v* git tags found; skipping tag alignment check")
	}
	if validationError := validateChangelogContent(string(rawBytes), latestTag); validationError != nil {
		t.Fatalf("%s: %v", changelogPath, validationError)
	}
}

func TestValidateChangelogContent(t *testing.T) {
	testCases := []struct {
		name      string
		content   string
		latestTag string
		wantError bool
	}{
		{
			name: "top equals latest short tag",
			content: `# Changelog

## Done (2026-12-06, v1.2.0)

- **Feature.** Added feature.
`,
			latestTag: "v1.2",
		},
		{
			name: "valid patch bump",
			content: `# Changelog

## Done (2026-12-11, v1.2.1)

- **Bug fix.** Fixed issue.

## Done (2026-12-06, v1.2.0)

- **Feature.** Added feature.
`,
			latestTag: "v1.2",
		},
		{
			name: "valid minor bump",
			content: `# Changelog

## Done (2026-12-11, v1.3.0)

- **New capability.** Added capability.

## Done (2026-12-06, v1.2.0)

- **Feature.** Added feature.
`,
			latestTag: "v1.2",
		},
		{
			name: "valid major bump",
			content: `# Changelog

## Done (2026-12-11, v2.0.0)

- **Breaking change.** Changed behavior.

## Done (2026-12-06, v1.2.0)

- **Feature.** Added feature.
`,
			latestTag: "v1.2",
		},
		{
			name: "invalid patch plus minor bump",
			content: `# Changelog

## Done (2026-12-11, v1.3.1)

- **Feature.** Added feature.

## Done (2026-12-06, v1.2.0)

- **Previous.** Previous item.
`,
			latestTag: "v1.2",
			wantError: true,
		},
		{
			name: "double patch bump",
			content: `# Changelog

## Done (2026-12-11, v1.2.2)

- **Fix.** Fixed issue.

## Done (2026-12-06, v1.2.0)

- **Previous.** Previous item.
`,
			latestTag: "v1.2",
			wantError: true,
		},
		{
			name: "two unreleased sections",
			content: `# Changelog

## Done (2026-12-11, v1.3.0)

- **Feature.** Added feature.

## Done (2026-12-10, v1.2.1)

- **Fix.** Fixed issue.

## Done (2026-12-06, v1.2.0)

- **Previous.** Previous item.
`,
			latestTag: "v1.2",
			wantError: true,
		},
		{
			name: "top older than latest tag",
			content: `# Changelog

## Done (2026-12-05, v1.1.0)

- **Older.** Older release.
`,
			latestTag: "v1.2",
			wantError: true,
		},
		{
			name: "malformed top heading missing patch",
			content: `# Changelog

## Done (2026-12-06, v1.2)

- **Feature.** Added feature.
`,
			latestTag: "v1.2",
			wantError: true,
		},
		{
			name: "malformed top heading invalid date",
			content: `# Changelog

## Done (2026-13-40, v1.2.0)

- **Feature.** Added feature.
`,
			latestTag: "v1.2",
			wantError: true,
		},
		{
			name: "empty top section",
			content: `# Changelog

## Done (2026-12-06, v1.2.0)

## Done (2026-12-05, v1.1.0)

- **Older.** Older release.
`,
			latestTag: "v1.2",
			wantError: true,
		},
		{
			name: "empty latest tag passes structural check",
			content: `# Changelog

## Done (2026-12-06, v1.2.0)

- **Feature.** Added feature.
`,
			latestTag: "",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			validationError := validateChangelogContent(testCase.content, testCase.latestTag)
			if testCase.wantError && validationError == nil {
				t.Fatalf("expected error, got nil")
			}
			if !testCase.wantError && validationError != nil {
				t.Fatalf("unexpected error: %v", validationError)
			}
		})
	}
}
