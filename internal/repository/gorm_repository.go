package repository

import (
	"context"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GormRepository provides typed SQLite operations through internal/db/query.
// The handle stays at the base *gorm.DB. Each call derives its own session
// from it, so reused handles never leak conditions across calls.
type GormRepository[T any] struct {
	database   *gorm.DB
	keyColumns []clause.Column
}

// NewGormRepository creates a typed repository on the given handle.
// keyColumns names the primary key columns for upsert conflict targets, so
// secondary unique violations surface as duplicates instead of overwrites.
func NewGormRepository[T any](database *gorm.DB, keyColumns ...string) *GormRepository[T] {
	columns := make([]clause.Column, 0, len(keyColumns))
	for _, name := range keyColumns {
		columns = append(columns, clause.Column{Name: name})
	}
	return &GormRepository[T]{database: database, keyColumns: columns}
}

// Get returns the first row matching the given conditions.
// A miss returns the domain not-found sentinel.
func (r *GormRepository[T]) Get(ctx context.Context, conditions ...clause.Expression) (T, error) {
	var empty T
	row, err := query.First[T](ctx, r.database, conditions...)
	if err != nil {
		return empty, db.Translate(err)
	}
	return row, nil
}

// List returns every row matching the given conditions.
func (r *GormRepository[T]) List(ctx context.Context, conditions ...clause.Expression) ([]T, error) {
	rows, err := query.Find[T](ctx, r.database, conditions...)
	if err != nil {
		return nil, db.Translate(err)
	}
	return rows, nil
}

// Count returns the number of rows matching the given conditions.
func (r *GormRepository[T]) Count(ctx context.Context, conditions ...clause.Expression) (int64, error) {
	count, err := query.Count[T](ctx, r.database, conditions...)
	if err != nil {
		return 0, db.Translate(err)
	}
	return count, nil
}

// Upsert writes rows in batches. Primary key conflicts update every column;
// secondary unique violations return a duplicate error.
func (r *GormRepository[T]) Upsert(ctx context.Context, rows ...T) error {
	if len(rows) == 0 {
		return nil
	}
	if err := query.CreateInBatches(ctx, r.database, &rows, 500, clause.OnConflict{Columns: r.keyColumns, UpdateAll: true}); err != nil {
		return db.Translate(err)
	}
	return nil
}

// Delete removes rows matching the given conditions and returns the count.
func (r *GormRepository[T]) Delete(ctx context.Context, conditions ...clause.Expression) (int64, error) {
	affected, err := query.Delete[T](ctx, r.database, conditions...)
	if err != nil {
		return 0, db.Translate(err)
	}
	return affected, nil
}

// Clear removes every row. Maintenance and tests own this path.
// Global delete uses the traditional handle with AllowGlobalUpdate.
// This is the one listed use.
func (r *GormRepository[T]) Clear(ctx context.Context) error {
	var empty T
	result := r.database.WithContext(ctx).Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&empty)
	if result.Error != nil {
		return db.Translate(result.Error)
	}
	return nil
}
