package metrics

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"earthimaging/internal/domain"
)

var (
	HTTPRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "HTTP requests by method, route and status code.",
	}, []string{"method", "path", "code"})

	HTTPDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "HTTP request latency by method and route.",
		Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5},
	}, []string{"method", "path"})

	OrdersCreated = promauto.NewCounter(prometheus.CounterOpts{
		Name: "image_orders_created_total",
		Help: "Image orders created.",
	})

	OrderStatus = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "image_order_status_total",
		Help: "Applied order status transitions by target status.",
	}, []string{"status"})

	// result: published | ack | ignored | requeue | reject | interrupted | publish_error
	Messages = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "processor_messages_total",
		Help: "RabbitMQ message events by queue and result.",
	}, []string{"queue", "result"})

	ProcessorInflight = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "processor_inflight_orders",
		Help: "Orders currently being processed (unacked deliveries).",
	})
)

// Orders реализует service.OrderMetrics.
type Orders struct{}

func (Orders) OrderCreated() {
	OrdersCreated.Inc()
	OrderStatus.WithLabelValues(string(domain.StatusOrdered)).Inc()
}

func (Orders) StatusApplied(s domain.Status) { OrderStatus.WithLabelValues(string(s)).Inc() }

func (Orders) Published(queue string, err error) {
	if err != nil {
		Messages.WithLabelValues(queue, "publish_error").Inc()
		return
	}
	Messages.WithLabelValues(queue, "published").Inc()
}

// RegisterDBPool экспортирует состояние пула соединений PostgreSQL.
func RegisterDBPool(pool *pgxpool.Pool) {
	gauge := func(name, help string, f func(*pgxpool.Stat) float64) {
		promauto.NewGaugeFunc(prometheus.GaugeOpts{Name: name, Help: help},
			func() float64 { return f(pool.Stat()) })
	}
	gauge("db_pool_acquired_conns", "Connections in use.", func(s *pgxpool.Stat) float64 { return float64(s.AcquiredConns()) })
	gauge("db_pool_idle_conns", "Idle connections.", func(s *pgxpool.Stat) float64 { return float64(s.IdleConns()) })
	gauge("db_pool_max_conns", "Max pool size.", func(s *pgxpool.Stat) float64 { return float64(s.MaxConns()) })
	promauto.NewCounterFunc(prometheus.CounterOpts{
		Name: "db_pool_empty_acquire_total",
		Help: "Acquires that had to wait because the pool was exhausted.",
	}, func() float64 { return float64(pool.Stat().EmptyAcquireCount()) })
}
