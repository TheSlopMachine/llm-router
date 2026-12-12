package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheSlopMachine/lifecycle"
	"github.com/TheSlopMachine/lifecycle/directories"
	"github.com/TheSlopMachine/lifecycle/lifecycletest"
)

func release() *lifecycle.Program {
	return Program(lifecycle.Build{Version: "1.0.0", Commit: "test", Time: "now"})
}

func TestProgramValidates(t *testing.T) {
	program := release()
	if err := program.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrations(t *testing.T) {
	lifecycletest.Migrations(t, release(), "testdata/configuration")
}

func TestOldPackageFileStillServesItsValues(t *testing.T) {
	sandbox := lifecycletest.NewSandbox(t, "llm-router")
	path := sandbox.ConfigurationFile("llm-router", directories.ProfileProduction)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("PORT=9090\nNO_AUTH=true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := lifecycletest.Run(t, release(), "config", "get", "port")
	if result.Code != 0 || result.Output != "9090\n" {
		t.Fatalf("config get = %+v", result)
	}
	if migrated := lifecycletest.Run(t, release(), "status"); !strings.Contains(migrated.Errors, "migrated") {
		t.Errorf("status errors = %q, want the migration notice", migrated.Errors)
	}
	content, _ := os.ReadFile(path)
	if string(content) != "LLM_ROUTER_CONFIGURATION_VERSION=2\nLLM_ROUTER_PORT=9090\n" {
		t.Errorf("file = %q", content)
	}
}

func TestConfigListShowsRouterKeys(t *testing.T) {
	lifecycletest.NewSandbox(t, "llm-router")
	t.Setenv("LLM_ROUTER_CREDENTIALS_KEY", "c2VjcmV0")
	result := lifecycletest.Run(t, release(), "config", "list")
	if result.Code != 0 {
		t.Fatalf("config list = %+v", result)
	}
	for _, part := range []string{"LLM_ROUTER_DB_PATH", "main database file", "LLM_ROUTER_CREDENTIALS_KEY", "********"} {
		if !strings.Contains(result.Output, part) {
			t.Errorf("config list lacks %q:\n%s", part, result.Output)
		}
	}
	if strings.Contains(result.Output, "c2VjcmV0") {
		t.Error("config list shows the credential key")
	}
	if refused := lifecycletest.Run(t, release(), "config", "set", "ADMIN_PORT", "1"); refused.Code == 0 {
		t.Errorf("config set ADMIN_PORT = %+v, want refusal", refused)
	}
}

func TestBackupDatabaseCopiesMainFileAndWriteAheadLog(t *testing.T) {
	directory := t.TempDir()
	databasePath := filepath.Join(directory, "router.sqlite3")
	if err := os.WriteFile(databasePath, []byte("main"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(databasePath+"-wal", []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupPath, err := backupDatabase(databasePath)
	if err != nil || backupPath != databasePath+backupSuffix {
		t.Fatalf("backupDatabase = %q, %v", backupPath, err)
	}
	main, _ := os.ReadFile(backupPath)
	wal, _ := os.ReadFile(backupPath + "-wal")
	if string(main) != "main" || string(wal) != "wal" {
		t.Errorf("backup = %q and %q, want main and wal", main, wal)
	}
}

func TestBackupDatabaseDropsStaleLogCopy(t *testing.T) {
	directory := t.TempDir()
	databasePath := filepath.Join(directory, "router.sqlite3")
	if err := os.WriteFile(databasePath, []byte("main"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(databasePath+backupSuffix+"-wal", []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backupDatabase(databasePath); err != nil {
		t.Fatalf("backupDatabase: %v", err)
	}
	if _, err := os.Stat(databasePath + backupSuffix + "-wal"); !os.IsNotExist(err) {
		t.Errorf("stale log copy survives: %v", err)
	}
}

func TestBackupDatabaseReplacesALinkAtTheBackupPath(t *testing.T) {
	directory := t.TempDir()
	databasePath := filepath.Join(directory, "router.sqlite3")
	if err := os.WriteFile(databasePath, []byte("main"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(directory, "other")
	if err := os.WriteFile(other, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, databasePath+backupSuffix); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if _, err := backupDatabase(databasePath); err != nil {
		t.Fatalf("backupDatabase: %v", err)
	}
	if content, _ := os.ReadFile(other); string(content) != "other" {
		t.Errorf("the link target changed to %q", content)
	}
	if information, err := os.Lstat(databasePath + backupSuffix); err != nil || !information.Mode().IsRegular() {
		t.Errorf("backup = %v, %v, want a regular file", information, err)
	}
}

func TestBackupDatabaseWithoutDatabase(t *testing.T) {
	backupPath, err := backupDatabase(filepath.Join(t.TempDir(), "absent.sqlite3"))
	if err != nil || backupPath != "" {
		t.Errorf("backupDatabase = %q, %v, want empty and nil", backupPath, err)
	}
}
