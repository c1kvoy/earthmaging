package main

import (
	"context"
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
	"golang.org/x/crypto/bcrypt"

	"earthimaging/internal/broker"
	"earthimaging/internal/config"
	"earthimaging/internal/consumer"
	"earthimaging/internal/domain"
	"earthimaging/internal/handler"
	"earthimaging/internal/logging"
	"earthimaging/internal/metrics"
	"earthimaging/internal/repository"
	"earthimaging/internal/service"
)

func main() {
	cfg, err := config.LoadAPI()
	log := logging.New("api", cfg.LogLevel)
	if err != nil {
		log.Error("invalid config", "error", err)
		os.Exit(1)
	}
	if err := run(cfg, log); err != nil {
		log.Error("api stopped with error", "error", err)
		os.Exit(1)
	}
}

func run(cfg config.API, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := repository.Connect(ctx, cfg.DBDSN, cfg.DBMaxConns, log)
	if err != nil {
		return err
	}
	defer func() {
		pool.Close()
		log.Info("database pool closed")
	}()
	if err := repository.Migrate(ctx, pool, log); err != nil {
		return err
	}
	metrics.RegisterDBPool(pool)

	mq := broker.New(cfg.AMQPURL, "api", []string{domain.QueueNew, domain.QueueStatus}, log)
	defer func() {
		mq.Close() //nolint:errcheck
		log.Info("rabbitmq connection closed")
	}()

	testSvc := service.NewTestService(repository.NewTestRepository(pool))
	authSvc := service.NewAuthService(repository.NewUserRepository(pool), cfg.JWTSecret, cfg.JWTTTL, bcrypt.DefaultCost)
	orderSvc := service.NewOrderService(repository.NewOrderRepository(pool), mq, metrics.Orders{}, log)
	h := handler.New(testSvc, authSvc, orderSvc, log)

	srv := &http.Server{
		Addr:              ":" + cfg.HTTPPort,
		Handler:           h.Routes(promhttp.Handler()),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// фоновые задачи живут дольше HTTP: останавливаем их после Shutdown
	bgCtx, cancelBg := context.WithCancel(context.Background())
	defer cancelBg()
	var wg sync.WaitGroup

	statusConsumer := consumer.NewStatus(orderSvc, log)
	wg.Add(2)
	go func() {
		defer wg.Done()
		err := mq.Consume(bgCtx, domain.QueueStatus, cfg.StatusPrefetch, func(d amqp.Delivery) {
			statusConsumer.Handle(bgCtx, d)
		})
		if err != nil {
			log.Error("status consumer stopped", "error", err)
		}
	}()
	go func() {
		defer wg.Done()
		orderSvc.RunResender(bgCtx, 10*time.Second)
	}()

	errCh := make(chan error, 1)
	go func() {
		log.Info("http server started", "addr", srv.Addr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	var runErr error
	select {
	case <-ctx.Done():
		log.Info("shutdown signal received")
	case runErr = <-errCh:
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), config.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("http shutdown", "error", err)
	} else {
		log.Info("http server stopped")
	}
	cancelBg()
	wg.Wait()
	return runErr
}
