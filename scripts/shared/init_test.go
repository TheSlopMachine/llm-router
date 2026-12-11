package shared

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureClaudeSkillsLink(t *testing.T) {
	t.Run("creates symlink and skips when up to date", func(t *testing.T) {
		root := t.TempDir()
		skillDirectory := filepath.Join(root, ".agents", "skills", "example-skill")
		if err := os.MkdirAll(skillDirectory, 0755); err != nil {
			t.Fatalf("create skills directory: %v", err)
		}
		skillFile := filepath.Join(skillDirectory, "SKILL.md")
		if err := os.WriteFile(skillFile, []byte("name: example-skill\n"), 0644); err != nil {
			t.Fatalf("write skill file: %v", err)
		}

		if err := EnsureClaudeSkillsLink(root); err != nil {
			t.Fatalf("first EnsureClaudeSkillsLink: %v", err)
		}

		linkPath := filepath.Join(root, ".claude", "skills")
		info, err := os.Lstat(linkPath)
		if err != nil {
			t.Fatalf("lstat symlink: %v", err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected symlink at %s, got mode %v", linkPath, info.Mode())
		}

		linkedSkillFile := filepath.Join(linkPath, "example-skill", "SKILL.md")
		if _, err := os.Stat(linkedSkillFile); err != nil {
			t.Fatalf("traverse symlink to %s: %v", linkedSkillFile, err)
		}

		if err := EnsureClaudeSkillsLink(root); err != nil {
			t.Fatalf("second EnsureClaudeSkillsLink: %v", err)
		}
	})

	t.Run("replaces stale symlink target", func(t *testing.T) {
		root := t.TempDir()
		skillsDirectory := filepath.Join(root, ".agents", "skills")
		if err := os.MkdirAll(skillsDirectory, 0755); err != nil {
			t.Fatalf("create skills directory: %v", err)
		}
		claudeDirectory := filepath.Join(root, ".claude")
		if err := os.MkdirAll(claudeDirectory, 0755); err != nil {
			t.Fatalf("create .claude directory: %v", err)
		}
		linkPath := filepath.Join(claudeDirectory, "skills")
		if err := os.Symlink(filepath.Join("..", "other"), linkPath); err != nil {
			t.Fatalf("seed stale symlink: %v", err)
		}

		if err := EnsureClaudeSkillsLink(root); err != nil {
			t.Fatalf("EnsureClaudeSkillsLink: %v", err)
		}

		target, err := os.Readlink(linkPath)
		if err != nil {
			t.Fatalf("readlink: %v", err)
		}
		if filepath.ToSlash(filepath.Clean(target)) != "../.agents/skills" {
			t.Fatalf("expected target ../.agents/skills, got %q", target)
		}
	})

	t.Run("refuses non-symlink directory", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".agents", "skills"), 0755); err != nil {
			t.Fatalf("create skills directory: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(root, ".claude", "skills"), 0755); err != nil {
			t.Fatalf("create blocking directory: %v", err)
		}

		if err := EnsureClaudeSkillsLink(root); err == nil {
			t.Fatal("expected error for non-symlink .claude/skills")
		}
	})

	t.Run("fails when .agents/skills is missing", func(t *testing.T) {
		root := t.TempDir()
		if err := EnsureClaudeSkillsLink(root); err == nil {
			t.Fatal("expected error when .agents/skills does not exist")
		}
	})
}

func TestEnsureEmbedStub(t *testing.T) {
	root := t.TempDir()
	archivePath := WebBundlePath(root)

	if err := EnsureEmbedStub(root, "localhost", "38080"); err != nil {
		t.Fatalf("first EnsureEmbedStub: %v", err)
	}
	info, err := os.Stat(archivePath)
	if err != nil {
		t.Fatalf("stat created stub: %v", err)
	}
	if info.Size() == 0 {
		t.Fatal("expected non-empty stub archive")
	}

	sentinel := []byte("existing-archive")
	if err := os.WriteFile(archivePath, sentinel, 0644); err != nil {
		t.Fatalf("write sentinel archive: %v", err)
	}
	if err := EnsureEmbedStub(root, "localhost", "38080"); err != nil {
		t.Fatalf("second EnsureEmbedStub: %v", err)
	}
	got, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("read sentinel archive: %v", err)
	}
	if string(got) != string(sentinel) {
		t.Fatalf("EnsureEmbedStub overwrote existing archive: got %q, want %q", got, sentinel)
	}
}
