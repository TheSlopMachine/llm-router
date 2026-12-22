// Package ranking orders models by the Veritas LLM rank
// (github.com/TheSlopMachine/veritas-llm-rank). The rank lists verified
// models first, then provisional ones, each by overall score.
package ranking

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/modelname"
)

// ErrInvalidTable reports a ranking file the router cannot read.
var ErrInvalidTable = errors.New("invalid model ranking")

// Columns the table reads. Each names the same model: the Veritas id, the
// display name, the OpenRouter id and the Hugging Face id.
const (
	columnRank        = "rank"
	columnIdentifier  = "id"
	columnName        = "name"
	columnOpenRouter  = "openrouter_id"
	columnHuggingFace = "hf_id"
)

// Table maps model names to their Veritas rank (1 is best).
type Table struct {
	ranks  modelname.Index[int]
	models int
}

// Parse reads a Veritas models.csv. A file without the read columns, without
// rows or with a rank that is not a positive integer fails with
// ErrInvalidTable.
func Parse(reader io.Reader) (*Table, error) {
	records := csv.NewReader(reader)
	header, err := records.Read()
	if err != nil {
		return nil, fmt.Errorf("%w: read header: %v", ErrInvalidTable, err)
	}
	indexes := map[string]int{}
	for index, column := range header {
		indexes[strings.TrimSpace(column)] = index
	}
	for _, column := range []string{columnRank, columnIdentifier, columnName, columnOpenRouter, columnHuggingFace} {
		if _, ok := indexes[column]; !ok {
			return nil, fmt.Errorf("%w: missing column %q", ErrInvalidTable, column)
		}
	}
	table := &Table{}
	for line := 2; ; line++ {
		row, err := records.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %v", ErrInvalidTable, line, err)
		}
		rank, err := strconv.Atoi(strings.TrimSpace(row[indexes[columnRank]]))
		if err != nil || rank < 1 {
			return nil, fmt.Errorf("%w: line %d: rank %q is not a positive integer", ErrInvalidTable, line, row[indexes[columnRank]])
		}
		table.models++
		for _, column := range []string{columnIdentifier, columnName, columnOpenRouter, columnHuggingFace} {
			table.ranks.Add(row[indexes[column]], rank, func(current int) bool { return rank < current })
		}
	}
	if table.models == 0 {
		return nil, fmt.Errorf("%w: no models", ErrInvalidTable)
	}
	return table, nil
}

// Models counts the ranked models.
func (t *Table) Models() int {
	if t == nil {
		return 0
	}
	return t.models
}

// Rank returns the rank of a model name, matched by modelname.Index. A nil
// table ranks nothing.
func (t *Table) Rank(modelName string) (int, bool) {
	if t == nil {
		return 0, false
	}
	return t.ranks.Find(modelName)
}

// Compare orders two model names for a stable sort (CompareRanks).
func (t *Table) Compare(first, second string) int {
	firstRank, _ := t.Rank(first)
	secondRank, _ := t.Rank(second)
	return CompareRanks(firstRank, secondRank)
}

// CompareRanks orders two ranks for a stable sort, 0 meaning unranked:
// ranked before unranked, better rank first. Unranked compare equal, so
// they keep their order.
func CompareRanks(first, second int) int {
	switch {
	case first > 0 && second > 0:
		return first - second
	case first > 0:
		return -1
	case second > 0:
		return 1
	default:
		return 0
	}
}
