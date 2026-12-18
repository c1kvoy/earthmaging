// Package broker — клиент RabbitMQ с автоматическим переподключением,
// publisher confirms и ручным подтверждением (ack) сообщений.
package broker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

var ErrClosed = errors.New("broker client closed")

const (
	minBackoff = 500 * time.Millisecond
	maxBackoff = 10 * time.Second
)

type Client struct {
	url    string
	name   string
	queues []string
	log    *slog.Logger

	mu     sync.Mutex
	conn   *amqp.Connection
	pubCh  *amqp.Channel
	closed bool

	// down — брокер сейчас недоступен; WARN пишется один раз на обрыв,
	// а не от каждой горутины, которая ждёт соединения
	down atomic.Bool
}

// New не подключается сразу: соединение устанавливается лениво
// при первом Publish/Consume и восстанавливается после обрыва.
func New(url, name string, queues []string, log *slog.Logger) *Client {
	return &Client{url: url, name: name, queues: queues, log: log.With("component", "rabbitmq")}
}

// ensure гарантирует живое соединение и publish-канал; ретраит с
// экспоненциальной задержкой до успеха или отмены ctx.
func (c *Client) ensure(ctx context.Context) error {
	backoff := minBackoff
	for {
		err := c.tryConnect()
		if err == nil || errors.Is(err, ErrClosed) {
			return err
		}
		if c.down.CompareAndSwap(false, true) {
			c.log.Warn("rabbitmq unavailable, retrying", "error", err)
		} else {
			c.log.Debug("rabbitmq still unavailable", "error", err, "retry_in", backoff.String())
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("connect to rabbitmq: %w (last error: %v)", ctx.Err(), err)
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (c *Client) tryConnect() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if c.conn != nil && !c.conn.IsClosed() {
		if c.pubCh != nil && !c.pubCh.IsClosed() {
			return nil
		}
		ch, err := c.openPublishChannel(c.conn)
		if err != nil {
			return err
		}
		c.pubCh = ch
		return nil
	}

	conn, err := amqp.DialConfig(c.url, amqp.Config{
		Heartbeat:  10 * time.Second,
		Properties: amqp.Table{"connection_name": c.name},
	})
	if err != nil {
		return err
	}
	ch, err := c.openPublishChannel(conn)
	if err != nil {
		conn.Close()
		return err
	}
	c.conn, c.pubCh = conn, ch
	if c.down.Swap(false) {
		c.log.Info("reconnected to rabbitmq")
	} else {
		c.log.Info("connected to rabbitmq")
	}
	return nil
}

// openPublishChannel объявляет durable-очереди и включает publisher confirms.
func (c *Client) openPublishChannel(conn *amqp.Connection) (*amqp.Channel, error) {
	ch, err := conn.Channel()
	if err != nil {
		return nil, err
	}
	for _, q := range c.queues {
		if _, err := ch.QueueDeclare(q, true, false, false, false, nil); err != nil {
			ch.Close()
			return nil, fmt.Errorf("declare queue %s: %w", q, err)
		}
	}
	if err := ch.Confirm(false); err != nil {
		ch.Close()
		return nil, fmt.Errorf("enable confirms: %w", err)
	}
	return ch, nil
}

// Publish отправляет persistent-сообщение в очередь и ждёт подтверждения брокера.
func (c *Client) Publish(ctx context.Context, queue string, body []byte) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := c.ensure(ctx); err != nil {
			return err
		}
		c.mu.Lock()
		ch := c.pubCh
		c.mu.Unlock()

		dc, err := ch.PublishWithDeferredConfirmWithContext(ctx, "", queue, false, false, amqp.Publishing{
			ContentType:  "application/json",
			DeliveryMode: amqp.Persistent,
			Timestamp:    time.Now(),
			Body:         body,
		})
		if err == nil {
			var acked bool
			acked, err = dc.WaitContext(ctx)
			if err == nil && acked {
				return nil
			}
			if err == nil {
				err = errors.New("message nacked by broker")
			}
		}
		lastErr = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return lastErr
}

// Consume читает очередь с ручным ack и переподключается при обрыве.
// handle обязан сам вызвать d.Ack/Nack/Reject. Блокирует до отмены ctx.
func (c *Client) Consume(ctx context.Context, queue string, prefetch int, handle func(amqp.Delivery)) error {
	for {
		if err := c.ensure(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		err := c.consumeOnce(ctx, queue, prefetch, handle)
		if ctx.Err() != nil {
			return nil
		}
		c.log.Warn("consumer interrupted, reconnecting", "queue", queue, "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(minBackoff):
		}
	}
}

func (c *Client) consumeOnce(ctx context.Context, queue string, prefetch int, handle func(amqp.Delivery)) error {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return errors.New("no connection")
	}

	ch, err := conn.Channel()
	if err != nil {
		return err
	}
	// закрытие канала вернёт все неподтверждённые сообщения в очередь
	defer ch.Close()

	if _, err := ch.QueueDeclare(queue, true, false, false, false, nil); err != nil {
		return err
	}
	if err := ch.Qos(prefetch, 0, false); err != nil {
		return err
	}
	deliveries, err := ch.Consume(queue, c.name, false, false, false, false, nil)
	if err != nil {
		return err
	}
	c.log.Info("consuming", "queue", queue, "prefetch", prefetch)

	for {
		select {
		case <-ctx.Done():
			return nil
		case d, ok := <-deliveries:
			if !ok {
				return errors.New("delivery channel closed")
			}
			handle(d)
		}
	}
}

// Close закрывает канал и соединение; дальнейшие вызовы вернут ErrClosed.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	var errs []error
	if c.pubCh != nil && !c.pubCh.IsClosed() {
		errs = append(errs, c.pubCh.Close())
	}
	if c.conn != nil && !c.conn.IsClosed() {
		errs = append(errs, c.conn.Close())
	}
	return errors.Join(errs...)
}
