package handler

import (
	"context"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"earthimaging/internal/domain"
)

type TestService interface {
	Hello(ctx context.Context) (string, error)
	SaveRecord(ctx context.Context, value string) (int64, error)
}

type AuthService interface {
	Register(ctx context.Context, login, password string) (int64, error)
	Login(ctx context.Context, login, password string) (token string, userID int64, err error)
	ParseToken(token string) (int64, error)
}

type OrderService interface {
	Create(ctx context.Context, userID int64, in domain.NewOrder) (domain.ImageOrder, error)
	List(ctx context.Context, userID int64) ([]domain.ImageOrder, error)
}

type Handler struct {
	test   TestService
	auth   AuthService
	orders OrderService
	log    *slog.Logger
}

func New(test TestService, auth AuthService, orders OrderService, log *slog.Logger) *Handler {
	return &Handler{test: test, auth: auth, orders: orders, log: log}
}

type route struct {
	method string
	path   string
	h      http.HandlerFunc
}

// Routes собирает роутер. Маршруты группируются по пути, чтобы неверный
// метод давал 405 в JSON, а не текстовый ответ стандартного ServeMux.
func (h *Handler) Routes(metricsHandler http.Handler) http.Handler {
	routes := []route{
		{http.MethodGet, "/test", h.handleTest},
		{http.MethodPost, "/dbtest", h.handleDBTest},
		{http.MethodPost, "/register", h.handleRegister},
		{http.MethodPost, "/login", h.handleLogin},
		{http.MethodPost, "/images", h.requireAuth(h.handleCreateImage)},
		{http.MethodGet, "/images", h.requireAuth(h.handleListImages)},
		{http.MethodGet, "/metrics", metricsHandler.ServeHTTP},
	}

	byPath := map[string]map[string]http.HandlerFunc{}
	for _, r := range routes {
		if byPath[r.path] == nil {
			byPath[r.path] = map[string]http.HandlerFunc{}
		}
		byPath[r.path][r.method] = r.h
	}

	mux := http.NewServeMux()
	for path, methods := range byPath {
		mux.Handle(path, instrument(path, h.log, methodSwitch(methods)))
	}
	// healthcheck Docker: без метрик и access-лога, чтобы не засорять их каждые 5 с
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("/", instrument("other", h.log, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})))
	return h.recoverer(mux)
}

func methodSwitch(methods map[string]http.HandlerFunc) http.Handler {
	allowed := make([]string, 0, len(methods))
	for m := range methods {
		allowed = append(allowed, m)
	}
	sort.Strings(allowed)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h, ok := methods[r.Method]; ok {
			h(w, r)
			return
		}
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	})
}

func (h *Handler) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				h.log.ErrorContext(r.Context(), "panic in handler", "panic", rec)
				writeError(w, http.StatusInternalServerError, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}
