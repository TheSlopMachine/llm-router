package shared

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var skillNamePattern = regexp.MustCompile(`^[a-z0-9-]+$`)
var markdownLinkPattern = regexp.MustCompile(`\]\(([^)#\s]+)(?:#[^)]*)?\)`)

func TestSkillsValid(t *testing.T) {
	root, rootError := RootDir()
	if rootError != nil {
		t.Fatalf("resolve repo root: %v", rootError)
	}

	claudeFile, claudeError := os.ReadFile(filepath.Join(root, "CLAUDE.md"))
	if claudeError != nil {
		t.Fatalf("read CLAUDE.md: %v", claudeError)
	}
	if strings.TrimSpace(string(claudeFile)) != "@AGENTS.md" {
		t.Fatalf("expected CLAUDE.md to contain @AGENTS.md, got %q", strings.TrimSpace(string(claudeFile)))
	}

	skillsRoot := filepath.Join(root, ".agents", "skills")
	entries, entriesError := os.ReadDir(skillsRoot)
	if entriesError != nil {
		t.Fatalf("read .agents/skills: %v", entriesError)
	}

	allowedKeys := map[string]bool{
		"name":          true,
		"description":   true,
		"license":       true,
		"compatibility": true,
		"metadata":      true,
	}

	skillCount := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		skillCount++
		skillDirectory := filepath.Join(skillsRoot, entry.Name())
		skillFile := filepath.Join(skillDirectory, "SKILL.md")
		rawBytes, readError := os.ReadFile(skillFile)
		if readError != nil {
			t.Fatalf("read %s: %v", skillFile, readError)
		}
		content := string(rawBytes)
		frontmatter, body, ok := splitSkillFrontmatter(content)
		if !ok {
			t.Fatalf("%s: missing or invalid YAML frontmatter delimiters", skillFile)
		}
		fields := parseFrontmatterFields(t, skillFile, frontmatter)
		for key := range fields {
			if !allowedKeys[key] {
				t.Fatalf("%s: non-standard frontmatter key %q", skillFile, key)
			}
		}
		name := fields["name"]
		if name == "" {
			t.Fatalf("%s: missing frontmatter name", skillFile)
		}
		if name != entry.Name() {
			t.Fatalf("%s: frontmatter name %q does not match directory %q", skillFile, name, entry.Name())
		}
		if !skillNamePattern.MatchString(name) {
			t.Fatalf("%s: frontmatter name %q must match ^[a-z0-9-]+$", skillFile, name)
		}
		if strings.TrimSpace(fields["description"]) == "" {
			t.Fatalf("%s: missing frontmatter description", skillFile)
		}
		if strings.TrimSpace(body) == "" {
			t.Fatalf("%s: empty skill body", skillFile)
		}

		for _, match := range markdownLinkPattern.FindAllStringSubmatch(content, -1) {
			target := match[1]
			if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
				continue
			}
			resolved := filepath.Clean(filepath.Join(skillDirectory, filepath.FromSlash(target)))
			if _, statError := os.Stat(resolved); statError != nil {
				t.Fatalf("%s: broken relative link %q -> %s (%v)", skillFile, target, resolved, statError)
			}
		}
	}
	if skillCount == 0 {
		t.Fatalf("expected at least one skill directory under %s", skillsRoot)
	}

	checkNoEmDash(t, filepath.Join(root, "AGENTS.md"))
	walkError := filepath.WalkDir(skillsRoot, func(path string, entry fs.DirEntry, walkError error) error {
		if walkError != nil {
			return walkError
		}
		if !entry.IsDir() {
			checkNoEmDash(t, path)
		}
		return nil
	})
	if walkError != nil {
		t.Fatalf("walk %s: %v", skillsRoot, walkError)
	}
}

func splitSkillFrontmatter(content string) (string, string, bool) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", "", false
	}
	rest := strings.TrimPrefix(normalized, "---\n")
	endIndex := strings.Index(rest, "\n---\n")
	if endIndex < 0 {
		return "", "", false
	}
	return rest[:endIndex], rest[endIndex+5:], true
}

func parseFrontmatterFields(t *testing.T, skillFile string, frontmatter string) map[string]string {
	t.Helper()
	fields := make(map[string]string)
	currentKey := ""
	for _, line := range strings.Split(frontmatter, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			if currentKey != "" {
				fields[currentKey] = strings.TrimSpace(fields[currentKey] + " " + strings.TrimSpace(line))
			}
			continue
		}
		colonIndex := strings.Index(line, ":")
		if colonIndex <= 0 {
			t.Fatalf("%s: invalid frontmatter line %q", skillFile, line)
		}
		key := strings.TrimSpace(line[:colonIndex])
		value := strings.TrimSpace(line[colonIndex+1:])
		if _, exists := fields[key]; exists {
			t.Fatalf("%s: duplicate frontmatter key %q", skillFile, key)
		}
		fields[key] = value
		currentKey = key
	}
	return fields
}

func checkNoEmDash(t *testing.T, path string) {
	t.Helper()
	rawBytes, readError := os.ReadFile(path)
	if readError != nil {
		t.Fatalf("read %s: %v", path, readError)
	}
	if strings.ContainsRune(string(rawBytes), '\u2014') {
		t.Fatalf("%s contains U+2014 em dash; use ASCII hyphen or colon", path)
	}
}
