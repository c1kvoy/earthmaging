package repository

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"earthimaging/internal/domain"
)

const orderColumns = "id, user_id, area_name, lat, lon, resolution_m, status, image_url, created_at, updated_at"

type OrderRepository struct {
	pool *pgxpool.Pool
}

func NewOrderRepository(pool *pgxpool.Pool) *OrderRepository {
	return &OrderRepository{pool: pool}
}

func (r *OrderRepository) Create(ctx context.Context, o domain.ImageOrder) (domain.ImageOrder, error) {
	row := r.pool.QueryRow(ctx, `
		INSERT INTO image_orders (user_id, area_name, lat, lon, resolution_m, status)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING `+orderColumns,
		o.UserID, o.AreaName, o.Lat, o.Lon, o.ResolutionM, o.Status)
	return scanOrder(row)
}

func (r *OrderRepository) ListByUser(ctx context.Context, userID int64) ([]domain.ImageOrder, error) {
	rows, err := r.pool.Query(ctx,
		"SELECT "+orderColumns+" FROM image_orders WHERE user_id = $1 ORDER BY id DESC", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	orders := []domain.ImageOrder{}
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		orders = append(orders, o)
	}
	return orders, rows.Err()
}

// UpdateStatus атомарно меняет статус, только если текущий входит в from.
// Возвращает false, если переход не применён (повтор / устаревшее сообщение / нет заказа).
func (r *OrderRepository) UpdateStatus(ctx context.Context, id int64, to domain.Status, imageURL *string, from []domain.Status) (bool, error) {
	fromStr := make([]string, len(from))
	for i, s := range from {
		fromStr[i] = string(s)
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE image_orders
		SET status = $2, image_url = COALESCE($3, image_url), updated_at = now()
		WHERE id = $1 AND status = ANY($4)`,
		id, string(to), imageURL, fromStr)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (r *OrderRepository) MarkPublished(ctx context.Context, id int64) error {
	_, err := r.pool.Exec(ctx,
		"UPDATE image_orders SET published_at = now() WHERE id = $1 AND published_at IS NULL", id)
	return err
}

// ListUnpublished — заказы, не отправленные в брокер дольше olderThan.
func (r *OrderRepository) ListUnpublished(ctx context.Context, olderThan time.Duration, limit int) ([]domain.ImageOrder, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+orderColumns+` FROM image_orders
		WHERE published_at IS NULL AND created_at < now() - make_interval(secs => $1)
		ORDER BY created_at
		LIMIT $2`, olderThan.Seconds(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var orders []domain.ImageOrder
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		orders = append(orders, o)
	}
	return orders, rows.Err()
}

func scanOrder(row pgx.Row) (domain.ImageOrder, error) {
	var o domain.ImageOrder
	var status string
	err := row.Scan(&o.ID, &o.UserID, &o.AreaName, &o.Lat, &o.Lon, &o.ResolutionM,
		&status, &o.ImageURL, &o.CreatedAt, &o.UpdatedAt)
	o.Status = domain.Status(status)
	return o, err
}
