package ranking

import (
	"bytes"
	"embed"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/services/dataset"
)

// SourceURL is the published Veritas ranking.
const SourceURL = "https://raw.githubusercontent.com/TheSlopMachine/veritas-llm-rank/main/data/models.csv"

// DatasetName keys the stored download.
const DatasetName = "ranking"

// The pattern names the files so the committed .keep embeds too: a build
// without a downloaded snapshot still compiles.
//
//go:embed snapshot/*
var snapshotFiles embed.FS

// Service holds the ranking in use.
type Service struct {
	*dataset.Service[*Table]
}

// New builds the service. Construction performs no I/O.
func New(database *db.Database) *Service {
	return &Service{dataset.New(database, dataset.Definition[*Table]{
		Name: DatasetName, URL: SourceURL,
		Snapshot: snapshotFiles, SnapshotPath: "snapshot/models.csv.zst",
		Parse: func(body []byte) (*Table, error) { return Parse(bytes.NewReader(body)) },
		Count: (*Table).Models,
	})}
}

// Current returns the ranking in use; nil while none is loaded or without a
// service.
func (s *Service) Current() *Table {
	if s == nil {
		return nil
	}
	return s.Service.Current()
}
