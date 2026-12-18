package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"earthimaging/internal/domain"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

type fakeUsers struct {
	mu    sync.Mutex
	users map[string]domain.User
}

func (f *fakeUsers) Create(_ context.Context, login, hash string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.users == nil {
		f.users = map[string]domain.User{}
	}
	if _, ok := f.users[login]; ok {
		return 0, domain.ErrLoginTaken
	}
	id := int64(len(f.users) + 1)
	f.users[login] = domain.User{ID: id, Login: login, PasswordHash: hash}
	return id, nil
}

func (f *fakeUsers) GetByLogin(_ context.Context, login string) (domain.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.users[login]
	if !ok {
		return u, domain.ErrNotFound
	}
	return u, nil
}

func TestAuthRegisterLoginParse(t *testing.T) {
	svc := NewAuthService(&fakeUsers{}, "secret", time.Hour, bcrypt.MinCost)
	ctx := context.Background()

	id, err := svc.Register(ctx, "astro", "secret123")
	if err != nil || id != 1 {
		t.Fatalf("register: id=%d err=%v", id, err)
	}
	if _, err := svc.Register(ctx, "astro", "secret123"); !errors.Is(err, domain.ErrLoginTaken) {
		t.Fatalf("duplicate login: want ErrLoginTaken, got %v", err)
	}

	token, uid, err := svc.Login(ctx, "astro", "secret123")
	if err != nil || uid != 1 || token == "" {
		t.Fatalf("login: %v", err)
	}
	got, err := svc.ParseToken(token)
	if err != nil || got != 1 {
		t.Fatalf("parse: got=%d err=%v", got, err)
	}

	if _, _, err := svc.Login(ctx, "astro", "wrong-pass"); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, _, err := svc.Login(ctx, "nobody", "secret123"); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestAuthValidation(t *testing.T) {
	svc := NewAuthService(&fakeUsers{}, "secret", time.Hour, bcrypt.MinCost)
	cases := []struct{ login, pass string }{
		{"ab", "secret123"},
		{"this-login-is-way-too-long-for-us-x", "secret123"},
		{"bad login", "secret123"},
		{"astro", "123"},
	}
	for _, c := range cases {
		if _, err := svc.Register(context.Background(), c.login, c.pass); !domain.IsValidation(err) {
			t.Errorf("Register(%q, %q): want validation error, got %v", c.login, c.pass, err)
		}
	}
}

func TestParseTokenRejectsExpiredAndForeign(t *testing.T) {
	users := &fakeUsers{}
	svc := NewAuthService(users, "secret", time.Minute, bcrypt.MinCost)
	svc.Register(context.Background(), "astro", "secret123") //nolint:errcheck
	token, _, _ := svc.Login(context.Background(), "astro", "secret123")

	svc.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if _, err := svc.ParseToken(token); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("expired token accepted: %v", err)
	}

	other := NewAuthService(users, "another-secret", time.Minute, bcrypt.MinCost)
	if _, err := other.ParseToken(token); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("token with foreign signature accepted: %v", err)
	}
}

type fakeOrders struct {
	mu        sync.Mutex
	orders    map[int64]*domain.ImageOrder
	published map[int64]bool
}

func newFakeOrders() *fakeOrders {
	return &fakeOrders{orders: map[int64]*domain.ImageOrder{}, published: map[int64]bool{}}
}

func (f *fakeOrders) Create(_ context.Context, o domain.ImageOrder) (domain.ImageOrder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o.ID = int64(len(f.orders) + 1)
	o.CreatedAt = time.Now()
	f.orders[o.ID] = &o
	return o, nil
}

func (f *fakeOrders) ListByUser(_ context.Context, userID int64) ([]domain.ImageOrder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var res []domain.ImageOrder
	for _, o := range f.orders {
		if o.UserID == userID {
			res = append(res, *o)
		}
	}
	return res, nil
}

func (f *fakeOrders) UpdateStatus(_ context.Context, id int64, to domain.Status, url *string, from []domain.Status) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.orders[id]
	if !ok {
		return false, nil
	}
	for _, s := range from {
		if o.Status == s {
			o.Status = to
			if url != nil {
				o.ImageURL = url
			}
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeOrders) MarkPublished(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.published[id] = true
	return nil
}

func (f *fakeOrders) ListUnpublished(context.Context, time.Duration, int) ([]domain.ImageOrder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var res []domain.ImageOrder
	for id, o := range f.orders {
		if !f.published[id] {
			res = append(res, *o)
		}
	}
	return res, nil
}

type fakePub struct {
	mu   sync.Mutex
	err  error
	msgs [][]byte
}

func (p *fakePub) Publish(_ context.Context, _ string, body []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	p.msgs = append(p.msgs, body)
	return nil
}

type noMetrics struct{}

func (noMetrics) OrderCreated()               {}
func (noMetrics) StatusApplied(domain.Status) {}
func (noMetrics) Published(string, error)     {}

func f64(v float64) *float64 { return &v }

func validOrder() domain.NewOrder {
	return domain.NewOrder{AreaName: "Байконур", Lat: f64(45.96), Lon: f64(63.31), ResolutionM: f64(0.5)}
}

func TestCreateOrderValidation(t *testing.T) {
	svc := NewOrderService(newFakeOrders(), &fakePub{}, noMetrics{}, discard)
	bad := []func(o *domain.NewOrder){
		func(o *domain.NewOrder) { o.AreaName = "  " },
		func(o *domain.NewOrder) { o.Lat = f64(90.1) },
		func(o *domain.NewOrder) { o.Lat = nil },
		func(o *domain.NewOrder) { o.Lon = f64(-180.5) },
		func(o *domain.NewOrder) { o.ResolutionM = f64(0.2) },
		func(o *domain.NewOrder) { o.ResolutionM = f64(31) },
	}
	for i, mutate := range bad {
		in := validOrder()
		mutate(&in)
		if _, err := svc.Create(context.Background(), 1, in); !domain.IsValidation(err) {
			t.Errorf("case %d: want validation error, got %v", i, err)
		}
	}
}

func TestCreateOrderPublishes(t *testing.T) {
	repo, pub := newFakeOrders(), &fakePub{}
	svc := NewOrderService(repo, pub, noMetrics{}, discard)
	o, err := svc.Create(context.Background(), 1, validOrder())
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != domain.StatusOrdered || len(pub.msgs) != 1 || !repo.published[o.ID] {
		t.Fatalf("order not published: status=%s msgs=%d", o.Status, len(pub.msgs))
	}
}

func TestCreateOrderSurvivesBrokerOutage(t *testing.T) {
	repo, pub := newFakeOrders(), &fakePub{err: errors.New("broker down")}
	svc := NewOrderService(repo, pub, noMetrics{}, discard)
	o, err := svc.Create(context.Background(), 1, validOrder())
	if err != nil {
		t.Fatalf("create must succeed while broker is down: %v", err)
	}
	if repo.published[o.ID] {
		t.Fatal("order must stay unpublished")
	}

	pub.mu.Lock()
	pub.err = nil
	pub.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	svc.RunResender(ctx, 20*time.Millisecond)
	if !repo.published[o.ID] || len(pub.msgs) != 1 {
		t.Fatal("resender did not republish order")
	}
}

func TestApplyStatusForwardOnly(t *testing.T) {
	repo := newFakeOrders()
	svc := NewOrderService(repo, &fakePub{}, noMetrics{}, discard)
	ctx := context.Background()
	o, _ := svc.Create(ctx, 1, validOrder())

	steps := []struct {
		st      domain.Status
		url     string
		applied bool
	}{
		{domain.StatusPlanned, "", true},
		{domain.StatusPlanned, "", false}, // повтор
		{domain.StatusCapturing, "", true},
		{domain.StatusPlanned, "", false}, // устаревшее
		{domain.StatusProcessing, "", true},
		{domain.StatusReady, "https://images.local/1.png", true},
		{domain.StatusFailed, "", false}, // после ready — нельзя
	}
	for _, s := range steps {
		applied, err := svc.ApplyStatus(ctx, domain.StatusMessage{OrderID: o.ID, Status: s.st, ImageURL: s.url})
		if err != nil || applied != s.applied {
			t.Fatalf("%s: applied=%v err=%v, want applied=%v", s.st, applied, err, s.applied)
		}
	}
	got := repo.orders[o.ID]
	if got.Status != domain.StatusReady || got.ImageURL == nil || *got.ImageURL != "https://images.local/1.png" {
		t.Fatalf("final state: %+v", got)
	}
}

func TestApplyStatusValidation(t *testing.T) {
	svc := NewOrderService(newFakeOrders(), &fakePub{}, noMetrics{}, discard)
	bad := []domain.StatusMessage{
		{OrderID: 0, Status: domain.StatusPlanned},
		{OrderID: 1, Status: "bogus"},
		{OrderID: 1, Status: domain.StatusOrdered},
		{OrderID: 1, Status: domain.StatusReady}, // без image_url
	}
	for _, m := range bad {
		if _, err := svc.ApplyStatus(context.Background(), m); !domain.IsValidation(err) {
			t.Errorf("%+v: want validation error, got %v", m, err)
		}
	}
}
