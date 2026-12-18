package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

const ShutdownTimeout = 10 * time.Second

type API struct {
	HTTPPort       string
	DBDSN          string
	DBMaxConns     int32
	JWTSecret      string
	JWTTTL         time.Duration
	AMQPURL        string
	StatusPrefetch int
	LogLevel       string
}

type Processor struct {
	AMQPURL         string
	MetricsPort     string
	Prefetch        int
	StepMin         time.Duration
	StepMax         time.Duration
	FailProbability float64
	ImageBaseURL    string
	LogLevel        string
}

func LoadAPI() (API, error) {
	var errs []error
	cfg := API{
		HTTPPort:       str("HTTP_PORT", "8080"),
		DBDSN:          os.Getenv("DB_DSN"),
		DBMaxConns:     int32(intVal("DB_MAX_CONNS", 20, &errs)),
		JWTSecret:      os.Getenv("JWT_SECRET"),
		JWTTTL:         duration("JWT_TTL", 24*time.Hour, &errs),
		AMQPURL:        str("AMQP_URL", "amqp://guest:guest@localhost:5672/"),
		StatusPrefetch: intVal("STATUS_PREFETCH", 50, &errs),
		LogLevel:       str("LOG_LEVEL", "info"),
	}
	if cfg.DBDSN == "" {
		errs = append(errs, errors.New("DB_DSN is required"))
	}
	if cfg.JWTSecret == "" {
		errs = append(errs, errors.New("JWT_SECRET is required"))
	}
	if cfg.JWTTTL <= 0 {
		errs = append(errs, errors.New("JWT_TTL must be positive"))
	}
	return cfg, errors.Join(errs...)
}

func LoadProcessor() (Processor, error) {
	var errs []error
	cfg := Processor{
		AMQPURL:         str("AMQP_URL", "amqp://guest:guest@localhost:5672/"),
		MetricsPort:     str("METRICS_PORT", "9100"),
		Prefetch:        intVal("PROCESSOR_PREFETCH", 100, &errs),
		StepMin:         duration("STEP_MIN", 2*time.Second, &errs),
		StepMax:         duration("STEP_MAX", 5*time.Second, &errs),
		FailProbability: floatVal("FAIL_PROBABILITY", 0.1, &errs),
		ImageBaseURL:    str("IMAGE_BASE_URL", "https://images.local"),
		LogLevel:        str("LOG_LEVEL", "info"),
	}
	if cfg.StepMin <= 0 || cfg.StepMax < cfg.StepMin {
		errs = append(errs, errors.New("STEP_MIN/STEP_MAX: need 0 < STEP_MIN <= STEP_MAX"))
	}
	if cfg.FailProbability < 0 || cfg.FailProbability > 1 {
		errs = append(errs, errors.New("FAIL_PROBABILITY must be in [0, 1]"))
	}
	if cfg.Prefetch <= 0 {
		errs = append(errs, errors.New("PROCESSOR_PREFETCH must be positive"))
	}
	return cfg, errors.Join(errs...)
}

func str(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func intVal(key string, def int, errs *[]error) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s: %w", key, err))
		return def
	}
	return n
}

func floatVal(key string, def float64, errs *[]error) float64 {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s: %w", key, err))
		return def
	}
	return f
}

func duration(key string, def time.Duration, errs *[]error) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s: %w", key, err))
		return def
	}
	return d
}
