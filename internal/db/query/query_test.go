package query

import (
	"context"
	"errors"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type sampleRecord struct {
	ID    string `gorm:"primaryKey"`
	Group string
	Score int
}

func openMemoryDB(t *testing.T) *gorm.DB {
	t.Helper()
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := database.AutoMigrate(&sampleRecord{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	sqlDB, err := database.DB()
	if err != nil {
		t.Fatalf("sql db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return database
}

func TestQueryCRUDOperationsAndClauseIsolation(t *testing.T) {
	ctx := context.Background()
	database := openMemoryDB(t)

	first := sampleRecord{ID: "a", Group: "alpha", Score: 10}
	if err := Create(ctx, database, &first); err != nil {
		t.Fatalf("Create: %v", err)
	}

	batch := []sampleRecord{
		{ID: "a", Group: "alpha", Score: 20},
		{ID: "b", Group: "alpha", Score: 30},
		{ID: "c", Group: "beta", Score: 40},
	}
	if err := CreateInBatches(ctx, database, &batch, 2, clause.OnConflict{DoNothing: true}); err != nil {
		t.Fatalf("CreateInBatches DoNothing: %v", err)
	}
	gotA, err := First[sampleRecord](ctx, database, clause.Eq{Column: "id", Value: "a"})
	if err != nil || gotA.Score != 10 {
		t.Fatalf("First after DoNothing = %+v, %v; want Score=10", gotA, err)
	}

	if err := CreateInBatches(ctx, database, &batch, 2, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
		t.Fatalf("CreateInBatches UpdateAll: %v", err)
	}
	gotA, err = First[sampleRecord](ctx, database, clause.Eq{Column: "id", Value: "a"})
	if err != nil || gotA.Score != 20 {
		t.Fatalf("First after UpdateAll = %+v, %v; want Score=20", gotA, err)
	}

	limit := 1
	ordered, err := Find[sampleRecord](ctx, database,
		clause.Eq{Column: "group", Value: "alpha"},
		clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "score"}, Desc: true}}},
		clause.Limit{Limit: &limit},
	)
	if err != nil || len(ordered) != 1 || ordered[0].ID != "b" {
		t.Fatalf("Find ordered/limited = %+v, %v; want [b]", ordered, err)
	}

	total, err := Count[sampleRecord](ctx, database, clause.Eq{Column: "group", Value: "alpha"})
	if err != nil || total != 2 {
		t.Fatalf("Count = %d, %v; want 2", total, err)
	}

	updated, err := Update[sampleRecord](ctx, database, "score", 99, clause.Eq{Column: "group", Value: "alpha"})
	if err != nil || updated != 2 {
		t.Fatalf("Update = %d, %v; want 2", updated, err)
	}

	deleted, err := Delete[sampleRecord](ctx, database, clause.Eq{Column: "id", Value: "b"})
	if err != nil || deleted != 1 {
		t.Fatalf("Delete = %d, %v; want 1", deleted, err)
	}

	if _, err := First[sampleRecord](ctx, database, clause.Eq{Column: "id", Value: "b"}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("First missing = %v, want ErrRecordNotFound", err)
	}

	if err := database.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		betaRows, err := Find[sampleRecord](ctx, transaction, clause.Eq{Column: "group", Value: "beta"})
		if err != nil || len(betaRows) != 1 {
			t.Fatalf("transaction first Find = %+v, %v", betaRows, err)
		}
		allRows, err := Find[sampleRecord](ctx, transaction)
		if err != nil || len(allRows) != 2 {
			t.Fatalf("transaction second Find (clause isolation) = %+v, %v; want 2 rows", allRows, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("transaction: %v", err)
	}
}
