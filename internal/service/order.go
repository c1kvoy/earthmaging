package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"earthimaging/internal/domain"
)

type OrderRepository interface {
	Create(ctx context.Context, o domain.ImageOrder) (domain.ImageOrder, error)
	ListByUser(ctx context.Context, userID int64) ([]domain.ImageOrder, error)
	UpdateStatus(ctx context.Context, id int64, to domain.Status, imageURL *string, from []domain.Status) (bool, error)
	MarkPublished(ctx context.Context, id int64) error
	ListUnpublished(ctx context.Context, olderThan time.Duration, limit int) ([]domain.ImageOrder, error)
}

type Publisher interface {
	Publish(ctx context.Context, queue string, body []byte) error
}

type OrderMetrics interface {
	OrderCreated()
	StatusApplied(s domain.Status)
	Published(queue string, err error)
}

const publishTimeout = 3 * time.Second

type OrderService struct {
	repo    OrderRepository
	pub     Publisher
	metrics OrderMetrics
	log     *slog.Logger
}

func NewOrderService(repo OrderRepository, pub Publisher, m OrderMetrics, log *slog.Logger) *OrderService {
	return &OrderService{repo: repo, pub: pub, metrics: m, log: log}
}

func validateNewOrder(in domain.NewOrder) (domain.ImageOrder, error) {
	name := strings.TrimSpace(in.AreaName)
	if n := utf8.RuneCountInString(name); n < 1 || n > 128 {
		return domain.ImageOrder{}, domain.NewValidationError("area_name must be 1-128 characters")
	}
	if in.Lat == nil || *in.Lat < -90 || *in.Lat > 90 {
		return domain.ImageOrder{}, domain.NewValidationError("lat is required and must be in [-90, 90]")
	}
	if in.Lon == nil || *in.Lon < -180 || *in.Lon > 180 {
		return domain.ImageOrder{}, domain.NewValidationError("lon is required and must be in [-180, 180]")
	}
	if in.ResolutionM == nil || *in.ResolutionM < 0.3 || *in.ResolutionM > 30 {
		return domain.ImageOrder{}, domain.NewValidationError("resolution_m is required and must be in [0.3, 30]")
	}
	return domain.ImageOrder{
		AreaName:    name,
		Lat:         *in.Lat,
		Lon:         *in.Lon,
		ResolutionM: *in.ResolutionM,
		Status:      domain.StatusOrdered,
	}, nil
}

func (s *OrderService) Create(ctx context.Context, userID int64, in domain.NewOrder) (domain.ImageOrder, error) {
	o, err := validateNewOrder(in)
	if err != nil {
		return o, err
	}
	o.UserID = userID
	o, err = s.repo.Create(ctx, o)
	if err != nil {
		return o, fmt.Errorf("create order: %w", err)
	}
	s.metrics.OrderCreated()
	// user_id и request_id добавляются в запись из ctx (см. logging.WithAttrs)
	s.log.InfoContext(ctx, "order created", "order_id", o.ID, "area_name", o.AreaName, "status", o.Status)

	// Ошибка публикации не ломает запрос: заказ уже в БД с published_at = NULL,
	// его переотправит RunResender, когда брокер станет доступен.
	s.publishNew(ctx, o)
	return o, nil
}

func (s *OrderService) publishNew(ctx context.Context, o domain.ImageOrder) bool {
	body, _ := json.Marshal(domain.NewOrderMessage{
		OrderID:     o.ID,
		ResolutionM: o.ResolutionM,
		CreatedAt:   o.CreatedAt,
	})
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishTimeout)
	defer cancel()
	err := s.pub.Publish(pubCtx, domain.QueueNew, body)
	s.metrics.Published(domain.QueueNew, err)
	if err != nil {
		s.log.WarnContext(ctx, "publish to broker failed, will retry", "order_id", o.ID, "error", err)
		return false
	}
	if err := s.repo.MarkPublished(pubCtx, o.ID); err != nil {
		s.log.WarnContext(ctx, "mark published failed", "order_id", o.ID, "error", err)
	}
	s.log.InfoContext(ctx, "order sent to processor", "order_id", o.ID, "queue", domain.QueueNew)
	return true
}

func (s *OrderService) List(ctx context.Context, userID int64) ([]domain.ImageOrder, error) {
	return s.repo.ListByUser(ctx, userID)
}

// ApplyStatus применяет статус от processor только вперёд по цепочке.
// applied=false — сообщение повторное/устаревшее и проигнорировано.
func (s *OrderService) ApplyStatus(ctx context.Context, msg domain.StatusMessage) (bool, error) {
	if msg.OrderID <= 0 {
		return false, domain.NewValidationError("order_id must be positive")
	}
	if !msg.Status.Valid() || msg.Status == domain.StatusOrdered {
		return false, domain.NewValidationError("unexpected status %q", msg.Status)
	}
	var imageURL *string
	if msg.Status == domain.StatusReady {
		if msg.ImageURL == "" {
			return false, domain.NewValidationError("image_url is required for status ready")
		}
		imageURL = &msg.ImageURL
	}

	applied, err := s.repo.UpdateStatus(ctx, msg.OrderID, msg.Status, imageURL, msg.Status.Predecessors())
	if err != nil {
		return false, fmt.Errorf("update status: %w", err)
	}
	if !applied {
		s.log.InfoContext(ctx, "status ignored (duplicate or stale)", "order_id", msg.OrderID, "status", msg.Status)
		return false, nil
	}
	s.metrics.StatusApplied(msg.Status)
	attrs := []any{"order_id", msg.OrderID, "status", msg.Status}
	if imageURL != nil {
		attrs = append(attrs, "image_url", *imageURL)
	}
	if msg.Status == domain.StatusFailed {
		s.log.WarnContext(ctx, "order failed: capture impossible (clouds)", attrs...)
	} else {
		s.log.InfoContext(ctx, "order status updated", attrs...)
	}
	return true, nil
}

// RunResender периодически переотправляет заказы, которые не удалось
// опубликовать при создании (брокер был недоступен). Блокирует до отмены ctx.
func (s *OrderService) RunResender(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		orders, err := s.repo.ListUnpublished(ctx, interval, 100)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Warn("list unpublished orders failed", "error", err)
			}
			continue
		}
		for _, o := range orders {
			if !s.publishNew(ctx, o) {
				break // брокер всё ещё недоступен — попробуем на следующем тике
			}
		}
	}
}
