package handler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"earthimaging/internal/logging"
	"earthimaging/internal/metrics"
)

type ctxKey int

const userIDKey ctxKey = iota

func UserIDFromContext(ctx context.Context) (int64, bool) {
	id, ok := ctx.Value(userIDKey).(int64)
	return id, ok
}

func withUserID(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, userIDKey, id)
}

// requireAuth: Authorization: Bearer <jwt> → user_id в context.
func (h *Handler) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
			writeError(w, http.StatusUnauthorized, "missing or malformed Authorization header")
			return
		}
		userID, err := h.auth.ParseToken(strings.TrimSpace(token))
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid or expired token")
			return
		}
		if rec, ok := w.(*statusRecorder); ok {
			rec.userID = userID
		}
		ctx := withUserID(r.Context(), userID)
		ctx = logging.WithAttrs(ctx, "user_id", userID)
		next(w, r.WithContext(ctx))
	}
}

type statusRecorder struct {
	http.ResponseWriter
	code   int
	userID int64
}

func (r *statusRecorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// instrument: request_id, метрики Prometheus и access-лог.
// path — шаблон маршрута (а не URL), чтобы не раздувать кардинальность меток.
func instrument(path string, log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		reqID := r.Header.Get("X-Request-ID")
		if reqID == "" || len(reqID) > 64 {
			reqID = newRequestID()
		}
		w.Header().Set("X-Request-ID", reqID)
		ctx := logging.WithAttrs(r.Context(), "request_id", reqID)

		rec := &statusRecorder{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rec, r.WithContext(ctx))

		dur := time.Since(start)
		metrics.HTTPRequests.WithLabelValues(r.Method, path, strconv.Itoa(rec.code)).Inc()
		metrics.HTTPDuration.WithLabelValues(r.Method, path).Observe(dur.Seconds())

		if path == "/metrics" {
			return // скрейп Prometheus каждые 5 с — не засоряем лог
		}
		level := slog.LevelInfo
		switch {
		case rec.code >= 500:
			level = slog.LevelError
		case rec.code >= 400:
			level = slog.LevelWarn
		}
		attrs := []any{
			"method", r.Method, "path", r.URL.Path, "code", rec.code,
			"duration_ms", float64(dur.Microseconds()) / 1000, "remote", r.RemoteAddr,
		}
		if rec.userID != 0 {
			attrs = append(attrs, "user_id", rec.userID)
		}
		log.Log(ctx, level, "http request", attrs...)
	})
}

func newRequestID() string {
	b := make([]byte, 8)
	rand.Read(b) //nolint:errcheck
	return hex.EncodeToString(b)
}
