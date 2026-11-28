package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/TheSlopMachine/llm-router/internal/config"
	"github.com/TheSlopMachine/llm-router/internal/i18n"
	"github.com/TheSlopMachine/llm-router/internal/instance"
	"github.com/TheSlopMachine/llm-router/internal/updater"
	"github.com/TheSlopMachine/llm-router/internal/version"
)

const (
	backupSuffix       = ".pre-update.bak"
	stagedCheckTimeout = 15 * time.Second
)

var updateOptions struct {
	check bool
	force bool
}

// installation is what update learns about its binary before it runs.
// manager is nil for a binary installed by hand.
type installation struct {
	executable string
	manager    *updater.Manager
}

func detectInstallation() (installation, error) {
	executable, err := os.Executable()
	if err != nil {
		return installation{}, i18n.Wrap(err, "daemon.resolve")
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	manager, err := updater.InstalledBy(executable)
	if err != nil {
		return installation{}, err
	}
	return installation{executable: executable, manager: manager}, nil
}

func newUpdateCommand() *cobra.Command {
	var found installation
	command := &cobra.Command{
		Use:   "update",
		Short: i18n.T("update.short"),
		Long:  i18n.T("update.long", updater.Repository, backupSuffix),
		Example: `  llm-router update --check
  llm-router update`,
		GroupID: groupMaintain,
		Args:    cobra.NoArgs,
		// A package manager that needs root keeps the root that every other
		// command gives up.
		PersistentPreRunE: func(command *cobra.Command, arguments []string) error {
			var err error
			if found, err = detectInstallation(); err != nil {
				return err
			}
			if found.manager != nil && found.manager.Privileged {
				return nil
			}
			return runAsConfigurationOwner(command, arguments)
		},
		RunE: func(command *cobra.Command, _ []string) error {
			return runUpdate(command, found)
		},
	}
	command.Flags().BoolVar(&updateOptions.check, "check", false, i18n.T("update.flag.check"))
	command.Flags().BoolVar(&updateOptions.force, "force", false, i18n.T("update.flag.force"))
	return command
}

func runUpdate(command *cobra.Command, found installation) error {
	ctx := command.Context()
	if inContainer() {
		return errors.New(i18n.T("update.container"))
	}
	current := versionInformation.Version
	currentVersion, currentErr := version.Parse(current)
	if currentErr != nil && !updateOptions.force && !updateOptions.check {
		return errors.New(i18n.T("update.devBuild", current))
	}
	if found.manager != nil && !updateOptions.check {
		return updateWithManager(command, found, current)
	}

	client := updater.Client{}
	release, err := client.Latest(ctx)
	if errors.Is(err, updater.ErrNoRelease) {
		return errors.New(i18n.T("update.noRelease"))
	}
	if err != nil {
		return err
	}
	latestVersion, err := version.Parse(release.Tag)
	if err != nil {
		return i18n.Wrap(err, "update.badTag", release.Tag)
	}

	order := -1
	if currentErr == nil {
		order = updater.Compare(currentVersion, latestVersion)
	}
	if updateOptions.check {
		switch {
		case currentErr != nil:
			fmt.Println(i18n.T("update.latestDev", latestVersion, current))
		case order < 0:
			fmt.Println(i18n.T("update.available", current, latestVersion))
		case order == 0:
			fmt.Println(i18n.T("update.upToDate", current))
		default:
			fmt.Println(i18n.T("update.newer", current, latestVersion))
		}
		return nil
	}
	if order >= 0 && !updateOptions.force {
		if order == 0 {
			fmt.Println(i18n.T("update.upToDate", current))
		} else {
			fmt.Println(i18n.T("update.newerForce", current, latestVersion))
		}
		return nil
	}
	return updateFromRelease(ctx, client, release, latestVersion, found.executable, current)
}

// updateFromRelease replaces the binary with the one of a GitHub release.
func updateFromRelease(ctx context.Context, client updater.Client, release updater.Release, latestVersion version.Version, executable, current string) error {
	assetName := updater.AssetName(runtime.GOOS, runtime.GOARCH)
	assetURL, found := release.Assets[assetName]
	if !found {
		return errors.New(i18n.T("update.noAsset", release.Tag, assetName))
	}
	checksumsURL, found := release.Assets[updater.ChecksumsAssetName]
	if !found {
		return errors.New(i18n.T("update.noChecksums", release.Tag, updater.ChecksumsAssetName))
	}
	applicationConfig, _, err := config.Load()
	if err != nil {
		return err
	}
	lockPath := lockPathFor(applicationConfig)
	restartDaemon, err := backgroundServerRuns(lockPath)
	if err != nil {
		return err
	}

	fmt.Println(i18n.T("update.downloading", release.Tag))
	archive, err := client.Download(ctx, assetURL, updater.MaxArchiveBytes)
	if err != nil {
		return err
	}
	checksums, err := client.Download(ctx, checksumsURL, updater.MaxChecksumBytes)
	if err != nil {
		return err
	}
	if err := updater.VerifyChecksum(checksums, assetName, archive); err != nil {
		return err
	}
	binary, err := updater.ExtractBinary(archive, executableName())
	if err != nil {
		return err
	}
	staging, err := updater.Stage(executable, binary)
	if err != nil {
		return err
	}
	if err := verifyStagedBinary(ctx, staging, latestVersion); err != nil {
		updater.Discard(staging)
		return err
	}

	// The swap waits for the daemon to exit: a daemon that does not stop
	// leaves the old binary in place.
	if restartDaemon {
		if _, _, err := stopInstance(lockPath, daemonStopTimeout); err != nil {
			updater.Discard(staging)
			return i18n.Wrap(err, "update.notApplied")
		}
	}
	// restore starts the old binary again after a failed step.
	restore := func(cause error) error {
		updater.Discard(staging)
		return resumeServer(applicationConfig, executable, restartDaemon, cause)
	}
	backupPath, err := backupDatabase(applicationConfig.DBPath)
	if err != nil {
		return restore(err)
	}
	previous, err := updater.Swap(executable, staging)
	if err != nil {
		return restore(err)
	}

	fmt.Println(i18n.T("update.done", current, latestVersion))
	fmt.Println(i18n.T("update.previous", previous))
	if backupPath != "" {
		fmt.Println(i18n.T("update.copy", backupPath))
	}
	if restartDaemon {
		started, err := startDaemon(applicationConfig, executable)
		if err != nil {
			return i18n.Wrap(err, "update.restartFailed")
		}
		printDaemonStarted(started, applicationConfig.Addr)
	}
	return nil
}

// updateWithManager upgrades the package with the package manager that
// installed it. The repository of the package decides which version is the
// latest: it follows a release by up to 15 minutes.
func updateWithManager(command *cobra.Command, found installation, current string) error {
	ctx := command.Context()
	manager := found.manager
	switch {
	case len(manager.Commands) == 0:
		return errors.New(i18n.T("update.packaged", manager.Name))
	case !manager.ReplacesRunning:
		return errors.New(i18n.T("update.packagedRunning", manager.Name, manager.CommandLine()))
	}
	applicationConfig, _, err := config.Load()
	if err != nil {
		return err
	}
	// The package scripts restart an installed service themselves.
	service, err := systemServiceFor()
	if err != nil {
		return err
	}
	lockPath := lockPathFor(applicationConfig)
	restartDaemon := false
	if service == nil {
		if restartDaemon, err = backgroundServerRuns(lockPath); err != nil {
			return err
		}
	}
	if restartDaemon {
		if _, _, err := stopInstance(lockPath, daemonStopTimeout); err != nil {
			return i18n.Wrap(err, "update.notApplied")
		}
	}
	backupPath, err := backupDatabase(applicationConfig.DBPath)
	if err != nil {
		return resumeServer(applicationConfig, found.executable, restartDaemon, err)
	}

	fmt.Println(i18n.T("update.viaManager", manager.Name, manager.CommandLine()))
	upgradeErr := manager.Upgrade(ctx)
	// Root returns to the owner of the configuration before the server
	// starts again.
	upgradeErr = errors.Join(upgradeErr, runAsConfigurationOwner(command, nil))
	if upgradeErr != nil {
		return resumeServer(applicationConfig, found.executable, restartDaemon, upgradeErr)
	}
	// A manager can move the binary: Homebrew and Nix keep one directory per
	// version, behind a link in PATH.
	binary, err := exec.LookPath(executableName())
	if err != nil {
		return resumeServer(applicationConfig, found.executable, restartDaemon, i18n.Wrap(err, "update.notInPath", executableName()))
	}
	latest, err := reportedVersion(ctx, binary)
	if err != nil {
		return resumeServer(applicationConfig, binary, restartDaemon, err)
	}

	if previous, err := version.Parse(current); err == nil && previous == latest {
		fmt.Println(i18n.T("update.noNewPackage", current, manager.Name))
	} else {
		fmt.Println(i18n.T("update.done", current, latest))
		if backupPath != "" {
			fmt.Println(i18n.T("update.copy", backupPath))
		}
	}
	if restartDaemon {
		started, err := startDaemon(applicationConfig, binary)
		if err != nil {
			return i18n.Wrap(err, "update.restartFailed")
		}
		printDaemonStarted(started, applicationConfig.Addr)
	}
	return nil
}

// backgroundServerRuns reports whether a background server holds the
// instance lock. A server in the foreground blocks the update.
func backgroundServerRuns(lockPath string) (bool, error) {
	holder, held, err := instance.Probe(lockPath)
	if err != nil {
		return false, err
	}
	if held && holder.Mode != instance.ModeDaemon {
		return false, errors.New(i18n.T("update.running", holder.Mode, holder.PID))
	}
	return held, nil
}

// resumeServer starts the background server that the update stopped, on
// executable, after a failed step. It returns cause, joined with the start
// failure.
func resumeServer(applicationConfig *config.Config, executable string, restart bool, cause error) error {
	if !restart {
		return cause
	}
	if _, err := startDaemon(applicationConfig, executable); err != nil {
		return errors.Join(cause, i18n.Wrap(err, "update.restoreFailed"))
	}
	return cause
}

func executableName() string {
	if runtime.GOOS == "windows" {
		return "llm-router.exe"
	}
	return "llm-router"
}

func inContainer() bool {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

// reportedVersion runs "binary version" and returns the version it prints.
// A wrong platform or a corrupt file fails here.
func reportedVersion(ctx context.Context, binary string) (version.Version, error) {
	ctx, cancel := context.WithTimeout(ctx, stagedCheckTimeout)
	defer cancel()
	output, err := exec.CommandContext(ctx, binary, "version").Output()
	if err != nil {
		return version.Version{}, i18n.Wrap(err, "update.binaryNoRun")
	}
	line, _, _ := strings.Cut(string(output), "\n")
	line = strings.TrimSpace(line)
	reported, err := version.Parse(strings.TrimPrefix(line, versionLinePrefix))
	if err != nil {
		return version.Version{}, i18n.Wrap(err, "update.binaryReport", line)
	}
	return reported, nil
}

// verifyStagedBinary runs the new binary once. A wrong platform or a
// corrupt file fails here, before anything is replaced.
func verifyStagedBinary(ctx context.Context, staging string, expected version.Version) error {
	reported, err := reportedVersion(ctx, staging)
	if err != nil {
		return err
	}
	if reported != expected {
		return errors.New(i18n.T("update.binaryVersion", reported, expected))
	}
	return nil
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
				_ = os.Remove(target)
				continue
			}
			return "", i18n.Wrap(err, "update.backup", source)
		}
	}
	return backupPath, nil
}

func copyFile(source, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	return output.Close()
}
