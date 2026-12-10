package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectFileBansGormGenericsAndAllowsQueryPackage(t *testing.T) {
	cases := []struct {
		name              string
		source            string
		expectedSubstring string
	}{
		{
			name: "bans gorm.G generic entry",
			source: `package sample

import (
	"context"
	"gorm.io/gorm"
)

type Row struct{ ID int }

func load(ctx context.Context, database *gorm.DB) ([]Row, error) {
	return gorm.G[Row](database).Find(ctx)
}
`,
			expectedSubstring: "banned call gorm.G[",
		},
		{
			name: "bans gorm.WithResult",
			source: `package sample

import (
	"context"
	"gorm.io/gorm"
)

func track(ctx context.Context) any {
	_ = ctx
	return gorm.WithResult()
}
`,
			expectedSubstring: "banned call gorm.WithResult(",
		},
		{
			name: "allows internal db query package",
			source: `package sample

import (
	"context"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Row struct{ ID int }

func load(ctx context.Context, database *gorm.DB) ([]Row, error) {
	return query.Find[Row](ctx, database, clause.Eq{Column: "id", Value: 1})
}
`,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			filePath := filepath.Join(t.TempDir(), "sample.go")
			if err := os.WriteFile(filePath, []byte(testCase.source), 0o600); err != nil {
				t.Fatalf("write sample.go: %v", err)
			}

			violations, err := inspectFile(filePath, "sample.go")
			if err != nil {
				t.Fatalf("inspectFile returned error: %v", err)
			}

			if testCase.expectedSubstring == "" {
				if len(violations) != 0 {
					t.Fatalf("expected 0 violations, got %v", violations)
				}
				return
			}

			if len(violations) != 1 || !strings.Contains(violations[0], testCase.expectedSubstring) {
				t.Fatalf("expected single violation containing %q, got %v", testCase.expectedSubstring, violations)
			}
		})
	}
}
