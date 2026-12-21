// Package cmd defines llm-router for the lifecycle framework: its settings,
// its server and the commands of its own.
package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/TheSlopMachine/lifecycle"
	"github.com/TheSlopMachine/lifecycle/instance"

	"github.com/TheSlopMachine/llm-router/internal/cli"
	"github.com/TheSlopMachine/llm-router/internal/config"
	"github.com/TheSlopMachine/llm-router/internal/credentialcipher"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/i18n"
	"github.com/TheSlopMachine/llm-router/internal/logging"
	"github.com/TheSlopMachine/llm-router/internal/server"
	"github.com/TheSlopMachine/llm-router/internal/services/admin"
)

// backupSuffix names the database copy that update keeps.
const backupSuffix = ".pre-update.bak"

// Program returns llm-router for build.
func Program(build lifecycle.Build) *lifecycle.Program {
	app := lifecycle.New("llm-router").
		Build(build).
		Summary("root.short").
		Text(i18n.Catalog)

	app.Configure(config.Schema).
		Migrations(config.Migrations...)

	app.Serve(serve).
		Daemon().
		Lock(func(current *lifecycle.Context) (string, error) {
			return config.LockPath(current.Values()), nil
		}).
		Status(dashboardStatus)

	app.Update("TheSlopMachine/llm-router").
		HomebrewTap("theslopmachine/packages").
		Before(backupBeforeUpdate)

	app.Command(newPasswordCommand).Group(lifecycle.GroupConfigure)
	app.Command(newLogsCommand).Group(lifecycle.GroupMaintain)
	app.Command(newPluginCommand).Group(lifecycle.GroupMaintain)

	return app
}

// routerConfig returns the Config of the instance a command acts on.
func routerConfig(command *cobra.Command) (*config.Config, error) {
	current := lifecycle.ContextOf(command)
	applicationConfig, err := config.FromValues(current.Values(), current.Layout())
	if err != nil {
		return nil, err
	}
	applicationConfig.Version = current.Build.Version
	return applicationConfig, nil
}

func serve(ctx context.Context, run lifecycle.Run) error {
	applicationConfig, err := config.FromValues(run.Values(), run.Layout())
	if err != nil {
		slog.Default().Error("Configuration fails to load", "operation", "run_server", "error", err)
		return err
	}
	applicationConfig.Version = run.Build.Version

	// The logger persists to the events database once the server wires it;
	// before that it renders stderr only.
	eventsHandler := logging.NewEventsHandler(os.Stderr, applicationConfig.LogLevel.SlogLevel(), nil)
	logger := slog.New(eventsHandler)
	logger.Debug("Configuration loads", "database", applicationConfig.DBPath, "cache", applicationConfig.CachePath, "events", applicationConfig.EventsPath)

	applicationServer, err := server.New(applicationConfig, logger, run.Updater)
	if errors.Is(err, admin.ErrPasswordNotSet) {
		logger.Error("Dashboard password is not set", "operation", "run_server", "reason", "password_not_set")
		return errors.New(i18n.T("serve.passwordNotSet"))
	}
	if err != nil {
		logger.Error("Server initialization fails", "operation", "run_server", "error", err)
		return i18n.Wrap(err, "serve.initFailed")
	}
	eventsHandler.SetService(applicationServer.EventsService())
	defer applicationServer.Close()

	markReady := func() {
		if err := run.Ready(applicationConfig.Addr); err != nil {
			logger.Warn("Instance lock ready mark fails", "operation", "run_server", "error", err)
		}
	}
	if err := applicationServer.Run(ctx, markReady); err != nil {
		logger.Error("Server run fails", "operation", "run_server", "error", err)
		return err
	}
	return nil
}

// openAdminService opens the databases for a short account command. With
// no server running the command owns the instance lock and closes the
// files with full maintenance. With a server running it opens next to it
// and only releases its handles: checkpoint and vacuum belong to the
// server.
func openAdminService(command *cobra.Command, applicationConfig *config.Config) (*admin.GormService, func(), error) {
	current := lifecycle.ContextOf(command)
	lockPath, err := current.LockPath()
	if err != nil {
		return nil, nil, err
	}
	lock, err := instance.Acquire(lockPath, instance.Info{
		Mode:       instance.ModeMaintenance,
		Executable: current.Installation.Executable,
		Version:    current.Build.Version,
	})
	serverRunning := false
	var held *instance.HeldError
	switch {
	case err == nil:
	case errors.As(err, &held):
		serverRunning = true
	default:
		return nil, nil, err
	}
	release := func() {
		if lock != nil {
			_ = lock.Release()
		}
	}
	if _, err := credentialcipher.InstallConfigured(applicationConfig.CredentialsKey, applicationConfig.CredentialsKeyFile); err != nil {
		release()
		return nil, nil, fmt.Errorf("install credential encryption key: %w", err)
	}
	database, err := db.OpenSQLite(command.Context(), applicationConfig.DBPath, applicationConfig.CachePath, applicationConfig.EventsPath)
	if err != nil {
		release()
		return nil, nil, err
	}
	closeDatabase := func() {
		if serverRunning {
			_ = database.Release()
			return
		}
		_ = database.Close()
		release()
	}
	return admin.NewGorm(database), closeDatabase, nil
}

// dashboardStatus adds whether the dashboard answers to `status`.
func dashboardStatus(_ context.Context, _ *lifecycle.Context, info instance.Info) []lifecycle.StatusRow {
	if info.Address == "" {
		return nil
	}
	value := i18n.T("status.value.silent")
	if dashboardAnswers(cli.DialAddress(info.Address)) {
		value = i18n.T("status.value.answering")
	}
	return []lifecycle.StatusRow{{Label: i18n.T("status.label.dashboard"), Value: value}}
}

// dashboardAnswers reports whether the status endpoint answers 200.
func dashboardAnswers(address string) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	response, err := client.Get("http://" + address + "/api/llm-router/status")
	if err != nil {
		return false
	}
	defer response.Body.Close()
	return response.StatusCode == http.StatusOK
}

// backupBeforeUpdate copies the database before a new binary migrates it:
// database migrations do not roll back.
func backupBeforeUpdate(_ context.Context, current *lifecycle.Context) ([]string, error) {
	backupPath, err := backupDatabase(config.DatabasePath.From(current.Values()))
	if err != nil || backupPath == "" {
		return nil, err
	}
	return []string{i18n.T("update.copy", backupPath)}, nil
}

// backupDatabase copies the main database file, and its write-ahead log
// when a crash left one, next to the original. Only one copy is kept. The
// server is stopped by now, so the files are quiet.
func backupDatabase(databasePath string) (string, error) {
	if _, err := os.Stat(databasePath); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	backupPath := databasePath + backupSuffix
	for _, suffix := range []string{"", "-wal"} {
		source := databasePath + suffix
		target := backupPath + suffix
		if err := copyFile(source, target); err != nil {
			if suffix == "-wal" && errors.Is(err, os.ErrNotExist) {
				if removeErr := os.Remove(target); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					return "", i18n.Wrap(removeErr, "update.backup", target)
				}
				continue
			}
			return "", i18n.Wrap(err, "update.backup", source)
		}
	}
	return backupPath, nil
}

// copyFile replaces target with a copy of source. The old target goes
// first and the copy is created new, so a link at target is never followed.
func copyFile(source, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	return output.Close()
}
