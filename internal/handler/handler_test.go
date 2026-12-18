package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"earthimaging/internal/domain"
)

type stubTest struct{}

func (stubTest) Hello(context.Context) (string, error)             { return "Hello!", nil }
func (stubTest) SaveRecord(context.Context, string) (int64, error) { return 1, nil }

type stubAuth struct{}

func (stubAuth) Register(_ context.Context, login, _ string) (int64, error) {
	if login == "taken" {
		return 0, domain.ErrLoginTaken
	}
	if len(login) < 3 {
		return 0, domain.NewValidationError("bad login")
	}
	return 42, nil
}

func (stubAuth) Login(_ context.Context, login, password string) (string, int64, error) {
	if login == "astro" && password == "secret123" {
		return "good-token", 1, nil
	}
	return "", 0, domain.ErrInvalidCredentials
}

func (stubAuth) ParseToken(token string) (int64, error) {
	switch token {
	case "good-token":
		return 1, nil
	case "other-token":
		return 2, nil
	}
	return 0, domain.ErrUnauthorized
}

type stubOrders struct{ byUser map[int64][]domain.ImageOrder }

func (s *stubOrders) Create(_ context.Context, userID int64, in domain.NewOrder) (domain.ImageOrder, error) {
	if in.Lat == nil || *in.Lat > 90 {
		return domain.ImageOrder{}, domain.NewValidationError("lat is required and must be in [-90, 90]")
	}
	o := domain.ImageOrder{ID: int64(len(s.byUser[userID]) + 1), UserID: userID, AreaName: in.AreaName, Status: domain.StatusOrdered}
	s.byUser[userID] = append(s.byUser[userID], o)
	return o, nil
}

func (s *stubOrders) List(_ context.Context, userID int64) ([]domain.ImageOrder, error) {
	return s.byUser[userID], nil
}

func newServer() http.Handler {
	h := New(stubTest{}, stubAuth{}, &stubOrders{byUser: map[int64][]domain.ImageOrder{}},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	return h.Routes(http.NotFoundHandler())
}

func call(t *testing.T, srv http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestTestEndpoint(t *testing.T) {
	rec := call(t, newServer(), http.MethodGet, "/test", "", "")
	if rec.Code != 200 || rec.Body.String() != "Hello!" {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestStatusCodes(t *testing.T) {
	srv := newServer()
	cases := []struct {
		name, method, path, token, body string
		code                            int
	}{
		{"register ok", "POST", "/register", "", `{"login":"astro","password":"secret123"}`, 201},
		{"register taken", "POST", "/register", "", `{"login":"taken","password":"secret123"}`, 409},
		{"register invalid", "POST", "/register", "", `{"login":"a","password":"secret123"}`, 400},
		{"register bad json", "POST", "/register", "", `{"login":`, 400},
		{"register unknown field", "POST", "/register", "", `{"login":"astro","password":"x","admin":true}`, 400},
		{"login ok", "POST", "/login", "", `{"login":"astro","password":"secret123"}`, 200},
		{"login wrong", "POST", "/login", "", `{"login":"astro","password":"nope"}`, 401},
		{"images no token", "POST", "/images", "", `{}`, 401},
		{"images bad token", "GET", "/images", "garbage", "", 401},
		{"images bad coords", "POST", "/images", "good-token", `{"area_name":"x","lat":91,"lon":0,"resolution_m":1}`, 400},
		{"images ok", "POST", "/images", "good-token", `{"area_name":"Байконур","lat":45.96,"lon":63.31,"resolution_m":0.5}`, 201},
		{"method not allowed", "DELETE", "/images", "", "", 405},
		{"unknown route", "GET", "/nope", "", "", 404},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := call(t, srv, c.method, c.path, c.token, c.body)
			if rec.Code != c.code {
				t.Fatalf("code=%d want %d body=%s", rec.Code, c.code, rec.Body.String())
			}
			if c.code >= 400 {
				var e map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e["error"] == "" {
					t.Fatalf("error body is not {\"error\": ...}: %s", rec.Body.String())
				}
			}
		})
	}
}

func TestUsersSeeOnlyOwnOrders(t *testing.T) {
	srv := newServer()
	body := `{"area_name":"Байконур","lat":45.96,"lon":63.31,"resolution_m":0.5}`
	call(t, srv, "POST", "/images", "good-token", body)
	call(t, srv, "POST", "/images", "good-token", body)
	call(t, srv, "POST", "/images", "other-token", body)

	var mine, theirs []imageResponse
	json.Unmarshal(call(t, srv, "GET", "/images", "good-token", "").Body.Bytes(), &mine)    //nolint:errcheck
	json.Unmarshal(call(t, srv, "GET", "/images", "other-token", "").Body.Bytes(), &theirs) //nolint:errcheck
	if len(mine) != 2 || len(theirs) != 1 {
		t.Fatalf("user1 sees %d, user2 sees %d", len(mine), len(theirs))
	}
}

func TestEmptyListIsArray(t *testing.T) {
	rec := call(t, newServer(), "GET", "/images", "good-token", "")
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("want [], got %s", rec.Body.String())
	}
}

func TestServiceErrorMapping(t *testing.T) {
	h := &Handler{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	h.serviceError(rec, httptest.NewRequest("GET", "/", nil), errors.New("db down"))
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "db down") {
		t.Fatalf("internal errors must be 500 without details: %d %s", rec.Code, rec.Body.String())
	}
}
