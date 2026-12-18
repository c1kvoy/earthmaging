package repository

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

type TestRepository struct {
	pool *pgxpool.Pool
}

func NewTestRepository(pool *pgxpool.Pool) *TestRepository {
	return &TestRepository{pool: pool}
}

// Greeting — нижний слой цепочки ЛР1 (handler → service → repository).
func (r *TestRepository) Greeting(context.Context) (string, error) {
	return "Hello!", nil
}

func (r *TestRepository) SaveRecord(ctx context.Context, value string) (int64, error) {
	var id int64
	err := r.pool.QueryRow(ctx,
		"INSERT INTO test_records (value) VALUES ($1) RETURNING id", value,
	).Scan(&id)
	return id, err
}
