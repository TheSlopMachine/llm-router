package cmd

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/spf13/cobra"

	"github.com/TheSlopMachine/llm-router/internal/i18n"
	"github.com/TheSlopMachine/llm-router/internal/services/events"
)

// pluginWatchPeriod is how often plugin dev reads the watched files.
const pluginWatchPeriod = 500 * time.Millisecond

// pluginLogKey names the event key that carries the plugin id.
const pluginLogKey = "plugin"

func runPluginDev(command *cobra.Command, arguments []string) error {
	file := arguments[0]
	information, err := os.Stat(file)
	if err != nil {
		return err
	}
	if information.IsDir() {
		return errors.New(i18n.T("plugin.dev.directory", file))
	}
	client, err := newAdminClient(command)
	if err != nil {
		return err
	}
	service, closeEvents, err := openEvents(command)
	if err != nil {
		return err
	}
	defer closeEvents()
	ctx, stop := signal.NotifyContext(command.Context(), os.Interrupt)
	defer stop()
	output := command.OutOrStdout()
	installer, err := newPluginInstaller(client, output)
	if err != nil {
		return err
	}
	session := &pluginDevSession{file: file, installer: installer, output: output}
	latest, err := service.Query(ctx, events.Query{Limit: 1})
	if err != nil {
		return i18n.Wrap(err, "logs.queryEvents")
	}
	var lastID int64
	for _, entry := range latest {
		lastID = max(lastID, entry.ID)
	}
	fmt.Fprintln(output, i18n.T("plugin.dev.watching", file))
	ticker := time.NewTicker(pluginWatchPeriod)
	defer ticker.Stop()
	for {
		if err := session.poll(ctx); err != nil && ctx.Err() == nil {
			return err
		}
		if session.pluginID != "" && ctx.Err() == nil {
			entries, err := service.Query(ctx, events.Query{
				Limit:   logsFollowLimit,
				Filters: []events.KeyFilter{{Key: pluginLogKey, Value: &session.pluginID}},
			})
			if err != nil && ctx.Err() == nil {
				return i18n.Wrap(err, "logs.queryEvents")
			}
			lastID = max(lastID, printEntries(newerThan(entries, lastID)))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// pluginDevSession reinstalls one plugin file whenever it or a local
// library changes.
type pluginDevSession struct {
	file      string
	installer *pluginInstaller
	output    io.Writer
	// pluginID is the id of the last source that passed the check.
	pluginID string
	seen     [sha256.Size]byte
	handled  [sha256.Size]byte
}

// poll reads the files and installs them once two reads in a row agree, so
// a half-written save is not installed. A failed check is printed and the
// router keeps the last good version.
func (session *pluginDevSession) poll(ctx context.Context) error {
	source, err := os.ReadFile(session.file)
	if err != nil {
		// Editors replace a file on save, so it can be missing for a moment.
		return nil
	}
	finder := &libraryFinder{byDirectory: map[string][]libraryFile{}}
	libraries, err := finder.find(session.file)
	if err != nil {
		return nil
	}
	digest := contentDigest(source, libraries)
	stable := digest == session.seen
	session.seen = digest
	if !stable || digest == session.handled {
		return nil
	}
	session.handled = digest
	preview, _, err := session.installer.install(ctx, source, libraries)
	if preview.ID != "" {
		session.pluginID = preview.ID
	}
	var refused *adminError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &refused):
		fmt.Fprintln(session.output, i18n.T("plugin.dev.failed", session.file, refused.Message))
		return nil
	case preview.Downgrade && !pluginOptions.force:
		fmt.Fprintln(session.output, i18n.T("plugin.dev.failed", session.file, err.Error()))
		return nil
	default:
		return err
	}
}

func contentDigest(source []byte, libraries []libraryFile) [sha256.Size]byte {
	hash := sha256.New()
	fmt.Fprintf(hash, "%d:", len(source))
	hash.Write(source)
	for _, library := range libraries {
		fmt.Fprintf(hash, "%s:%d:", library.name, len(library.source))
		hash.Write(library.source)
	}
	return [sha256.Size]byte(hash.Sum(nil))
}
