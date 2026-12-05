// Package ranking orders models by the Veritas LLM rank
// (github.com/TheSlopMachine/veritas-llm-rank). The rank lists verified
// models first, then provisional ones, each by overall score.
package ranking

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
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
	exact  map[string]int
	loose  map[string]int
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
	table := &Table{exact: map[string]int{}, loose: map[string]int{}}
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
			key := normalize(row[indexes[column]])
			if key == "" {
				continue
			}
			keepBest(table.exact, key, rank)
			keepBest(table.loose, stripSuffixes(key), rank)
		}
	}
	if table.models == 0 {
		return nil, fmt.Errorf("%w: no models", ErrInvalidTable)
	}
	return table, nil
}

func keepBest(ranks map[string]int, key string, rank int) {
	if current, ok := ranks[key]; !ok || rank < current {
		ranks[key] = rank
	}
}

// Models counts the ranked models.
func (t *Table) Models() int {
	if t == nil {
		return 0
	}
	return t.models
}

// Rank returns the rank of a model name. The name may carry a vendor prefix
// ("openai/gpt-oss-120b"), dots or a release suffix ("-preview",
// "-20250514"). A nil table ranks nothing.
func (t *Table) Rank(modelName string) (int, bool) {
	if t == nil {
		return 0, false
	}
	key := normalize(modelName)
	if key == "" {
		return 0, false
	}
	if rank, ok := t.exact[key]; ok {
		return rank, true
	}
	stripped := stripSuffixes(key)
	if rank, ok := t.exact[stripped]; ok {
		return rank, true
	}
	rank, ok := t.loose[stripped]
	return rank, ok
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

var separators = regexp.MustCompile(`[^a-z0-9]+`)

// normalize keeps the last path segment of a name in lower case with every
// run of other characters as one dash: "Qwen/Qwen3.8-27B" is "qwen3-8-27b".
func normalize(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if index := strings.LastIndex(name, "/"); index >= 0 {
		name = name[index+1:]
	}
	return strings.Trim(separators.ReplaceAllString(name, "-"), "-")
}

var (
	dateSuffix      = regexp.MustCompile(`-(\d{8}|\d{4}-\d{2}-\d{2}|\d{4})$`)
	releaseSuffixes = []string{"preview", "latest", "instruct", "it", "chat", "free", "exp"}
)

// stripSuffixes removes release dates and release words from the end of a
// normalized name: "gemini-3-flash-preview" is "gemini-3-flash".
func stripSuffixes(key string) string {
	for {
		before := key
		key = dateSuffix.ReplaceAllString(key, "")
		for _, suffix := range releaseSuffixes {
			key = strings.TrimSuffix(key, "-"+suffix)
		}
		if key == before {
			return key
		}
	}
}
