package main

import (
	"errors"
	"os"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

// Installs every plugin in the store dir into the running dev stack with
// `llm-router plugin install --yes`, run from the dev binary that make start
// builds and with the settings of the last start. Unchanged source and
// locked libraries skip.
func main() {
	root, err := shared.RootDir()
	if err != nil {
		shared.Failf("%v", err)
	}
	if _, err := os.Stat(shared.DevelopmentBinary()); errors.Is(err, os.ErrNotExist) {
		shared.Failf("no dev binary at %s: run `make start` first", shared.DevelopmentBinary())
	}
	store, err := shared.RootPath(shared.GetenvPath("UPLOAD_STORE_DIR", shared.DefaultStoreDir()))
	if err != nil {
		shared.Failf("store dir: %v", err)
	}
	params := shared.RecordedStartParams(shared.GetenvPath("PID_FILE", shared.DefaultPidFile()))
	code, err := shared.RunBackend(root, params.Settings(params.Port), "plugin", "install", store, "--yes")
	if err != nil {
		shared.Failf("plugin install: %v", err)
	}
	if code != 0 {
		os.Exit(code)
	}
}
