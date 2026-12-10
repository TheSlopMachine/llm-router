// Package query executes typed GORM statements on *gorm.DB without the
// generics interface wrapper, avoiding per-model method table stenciling.
package query

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func statement(ctx context.Context, handle *gorm.DB, clauses []clause.Expression) *gorm.DB {
	session := handle
	if !session.DryRun {
		session = session.Session(&gorm.Session{NewDB: true, Context: ctx})
	}
	if len(clauses) > 0 {
		session = session.Clauses(clauses...)
	}
	return session
}

// First returns the first row matching clauses.
func First[T any](ctx context.Context, handle *gorm.DB, clauses ...clause.Expression) (T, error) {
	var row T
	err := statement(ctx, handle, clauses).First(&row).Error
	return row, err
}

// Find returns every row matching clauses.
func Find[T any](ctx context.Context, handle *gorm.DB, clauses ...clause.Expression) ([]T, error) {
	var rows []T
	err := statement(ctx, handle, clauses).Find(&rows).Error
	return rows, err
}

// Count returns the number of rows matching clauses.
func Count[T any](ctx context.Context, handle *gorm.DB, clauses ...clause.Expression) (int64, error) {
	var model T
	var total int64
	err := statement(ctx, handle, clauses).Model(&model).Count(&total).Error
	return total, err
}

// Create inserts row with optional clauses.
func Create[T any](ctx context.Context, handle *gorm.DB, row *T, clauses ...clause.Expression) error {
	return statement(ctx, handle, clauses).Create(row).Error
}

// CreateInBatches inserts rows in batches of batchSize with optional clauses.
func CreateInBatches[T any](ctx context.Context, handle *gorm.DB, rows *[]T, batchSize int, clauses ...clause.Expression) error {
	return statement(ctx, handle, clauses).CreateInBatches(rows, batchSize).Error
}

// Update updates column to value for rows matching clauses and returns affected rows.
func Update[T any](ctx context.Context, handle *gorm.DB, column string, value any, clauses ...clause.Expression) (int64, error) {
	var model T
	result := statement(ctx, handle, clauses).Model(&model).Update(column, value)
	return result.RowsAffected, result.Error
}

// Delete removes rows matching clauses and returns affected rows.
func Delete[T any](ctx context.Context, handle *gorm.DB, clauses ...clause.Expression) (int64, error) {
	var model T
	result := statement(ctx, handle, clauses).Delete(&model)
	return result.RowsAffected, result.Error
}
