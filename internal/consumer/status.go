// Package consumer — транспортный адаптер api для очереди images.status
// (аналог handler, но для RabbitMQ).
package consumer

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"earthimaging/internal/domain"
	"earthimaging/internal/metrics"
)

type StatusApplier interface {
	ApplyStatus(ctx context.Context, msg domain.StatusMessage) (bool, error)
}

type Status struct {
	svc StatusApplier
	log *slog.Logger
}

func NewStatus(svc StatusApplier, log *slog.Logger) *Status {
	return &Status{svc: svc, log: log.With("component", "status_consumer", "queue", domain.QueueStatus)}
}

func (c *Status) Handle(ctx context.Context, d amqp.Delivery) {
	var msg domain.StatusMessage
	if err := json.Unmarshal(d.Body, &msg); err != nil {
		c.log.Error("malformed status message, rejecting", "error", err, "body", string(d.Body))
		c.settle(d.Reject(false), "reject")
		return
	}

	opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	applied, err := c.svc.ApplyStatus(opCtx, msg)
	switch {
	case domain.IsValidation(err):
		c.log.Error("invalid status message, rejecting", "error", err, "order_id", msg.OrderID)
		c.settle(d.Reject(false), "reject")
	case err != nil:
		if ctx.Err() != nil {
			metrics.Messages.WithLabelValues(domain.QueueStatus, "interrupted").Inc()
			return // канал закроется, сообщение вернётся в очередь
		}
		c.log.Error("apply status failed, requeue", "error", err, "order_id", msg.OrderID)
		time.Sleep(500 * time.Millisecond) // не крутить горячий цикл, если БД лежит
		c.settle(d.Nack(false, true), "requeue")
	case !applied:
		c.settle(d.Ack(false), "ignored")
	default:
		c.settle(d.Ack(false), "ack")
	}
}

func (c *Status) settle(err error, result string) {
	if err != nil {
		c.log.Warn("ack/nack failed (channel closed?)", "error", err, "result", result)
		return
	}
	metrics.Messages.WithLabelValues(domain.QueueStatus, result).Inc()
}
