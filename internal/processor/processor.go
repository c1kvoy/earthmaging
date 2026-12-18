// Package processor имитирует жизненный цикл съёмки:
// planned → capturing → processing → ready, либо capturing → failed.
package processor

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"earthimaging/internal/domain"
)

type Publisher interface {
	Publish(ctx context.Context, queue string, body []byte) error
}

type Config struct {
	StepMin         time.Duration
	StepMax         time.Duration
	FailProbability float64
	ImageBaseURL    string
}

type Processor struct {
	pub    Publisher
	cfg    Config
	log    *slog.Logger
	onSent func(err error)

	// подменяются в тестах
	randFloat func() float64
	sleep     func(ctx context.Context, d time.Duration) error
	now       func() time.Time
}

func New(pub Publisher, cfg Config, log *slog.Logger, onSent func(err error)) *Processor {
	if onSent == nil {
		onSent = func(error) {}
	}
	return &Processor{
		pub:       pub,
		cfg:       cfg,
		log:       log,
		onSent:    onSent,
		randFloat: rand.Float64,
		sleep:     sleepCtx,
		now:       time.Now,
	}
}

// Process проводит заказ по цепочке статусов. Ошибка — сообщение нужно
// вернуть в очередь (не ack); повторная обработка безопасна, т.к. api
// применяет статусы только вперёд.
func (p *Processor) Process(ctx context.Context, msg domain.NewOrderMessage) error {
	log := p.log.With("order_id", msg.OrderID)
	log.InfoContext(ctx, "order received", "resolution_m", msg.ResolutionM)

	steps := []domain.Status{domain.StatusPlanned, domain.StatusCapturing}
	for _, st := range steps {
		if err := p.step(ctx, log, msg.OrderID, st, ""); err != nil {
			return err
		}
	}

	if p.randFloat() < p.cfg.FailProbability {
		if err := p.step(ctx, log, msg.OrderID, domain.StatusFailed, ""); err != nil {
			return err
		}
		log.WarnContext(ctx, "capture failed: cloud cover over area")
		return nil
	}

	if err := p.step(ctx, log, msg.OrderID, domain.StatusProcessing, ""); err != nil {
		return err
	}
	url := fmt.Sprintf("%s/%d.png", p.cfg.ImageBaseURL, msg.OrderID)
	if err := p.step(ctx, log, msg.OrderID, domain.StatusReady, url); err != nil {
		return err
	}
	log.InfoContext(ctx, "order completed", "image_url", url)
	return nil
}

func (p *Processor) step(ctx context.Context, log *slog.Logger, orderID int64, st domain.Status, imageURL string) error {
	if err := p.sleep(ctx, p.delay()); err != nil {
		return err
	}
	body, _ := json.Marshal(domain.StatusMessage{
		OrderID:  orderID,
		Status:   st,
		ImageURL: imageURL,
		At:       p.now().UTC(),
	})
	err := p.pub.Publish(ctx, domain.QueueStatus, body)
	p.onSent(err)
	if err != nil {
		return fmt.Errorf("publish status %s: %w", st, err)
	}
	log.InfoContext(ctx, "status published", "status", st)
	return nil
}

func (p *Processor) delay() time.Duration {
	span := p.cfg.StepMax - p.cfg.StepMin
	if span <= 0 {
		return p.cfg.StepMin
	}
	return p.cfg.StepMin + time.Duration(p.randFloat()*float64(span))
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
