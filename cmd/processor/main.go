package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	amqp "github.com/rabbitmq/amqp091-go"

	"earthimaging/internal/broker"
	"earthimaging/internal/config"
	"earthimaging/internal/domain"
	"earthimaging/internal/logging"
	"earthimaging/internal/metrics"
	"earthimaging/internal/processor"
)

func main() {
	cfg, err := config.LoadProcessor()
	log := logging.New("processor", cfg.LogLevel)
	if err != nil {
		log.Error("invalid config", "error", err)
		os.Exit(1)
	}
	if err := run(cfg, log); err != nil {
		log.Error("processor stopped with error", "error", err)
		os.Exit(1)
	}
}

func run(cfg config.Processor, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	mq := broker.New(cfg.AMQPURL, "processor", []string{domain.QueueNew, domain.QueueStatus}, log)
	defer func() {
		mq.Close() //nolint:errcheck
		log.Info("rabbitmq connection closed")
	}()

	proc := processor.New(mq, processor.Config{
		StepMin:         cfg.StepMin,
		StepMax:         cfg.StepMax,
		FailProbability: cfg.FailProbability,
		ImageBaseURL:    cfg.ImageBaseURL,
	}, log, func(err error) { metrics.Orders{}.Published(domain.QueueStatus, err) })

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	srv := &http.Server{Addr: ":" + cfg.MetricsPort, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		log.Info("metrics server started", "addr", srv.Addr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server", "error", err)
		}
	}()

	var inflight sync.WaitGroup
	handle := func(d amqp.Delivery) {
		var msg domain.NewOrderMessage
		if err := json.Unmarshal(d.Body, &msg); err != nil || msg.OrderID <= 0 {
			log.Error("malformed order message, rejecting", "error", err, "body", string(d.Body))
			if d.Reject(false) == nil {
				metrics.Messages.WithLabelValues(domain.QueueNew, "reject").Inc()
			}
			return
		}
		if d.Redelivered {
			log.Info("order redelivered, restarting chain", "order_id", msg.OrderID)
		}
		inflight.Add(1)
		metrics.ProcessorInflight.Inc()
		go func() {
			defer inflight.Done()
			defer metrics.ProcessorInflight.Dec()
			if err := proc.Process(ctx, msg); err != nil {
				if ctx.Err() != nil {
					// shutdown: не ack — брокер вернёт сообщение в очередь
					log.Info("processing interrupted by shutdown", "order_id", msg.OrderID)
					metrics.Messages.WithLabelValues(domain.QueueNew, "interrupted").Inc()
					return
				}
				log.Error("processing failed, requeue", "order_id", msg.OrderID, "error", err)
				if d.Nack(false, true) == nil {
					metrics.Messages.WithLabelValues(domain.QueueNew, "requeue").Inc()
				}
				return
			}
			// ручной ack только после прохождения всей цепочки
			if err := d.Ack(false); err != nil {
				log.Warn("ack failed (channel closed?), message will be redelivered", "order_id", msg.OrderID, "error", err)
				return
			}
			metrics.Messages.WithLabelValues(domain.QueueNew, "ack").Inc()
		}()
	}

	consumeErr := mq.Consume(ctx, domain.QueueNew, cfg.Prefetch, handle)
	log.Info("shutdown signal received, waiting for in-flight orders")
	inflight.Wait()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), config.ShutdownTimeout)
	defer cancel()
	srv.Shutdown(shutdownCtx) //nolint:errcheck
	return consumeErr
}
