package processor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"earthimaging/internal/domain"
)

type recPub struct {
	statuses []domain.StatusMessage
	failAt   int
}

func (p *recPub) Publish(_ context.Context, queue string, body []byte) error {
	if queue != domain.QueueStatus {
		return errors.New("unexpected queue " + queue)
	}
	if p.failAt > 0 && len(p.statuses)+1 == p.failAt {
		return errors.New("broker down")
	}
	var m domain.StatusMessage
	json.Unmarshal(body, &m) //nolint:errcheck
	p.statuses = append(p.statuses, m)
	return nil
}

func newTestProcessor(pub Publisher, roll float64) *Processor {
	p := New(pub, Config{StepMin: time.Millisecond, StepMax: time.Millisecond, FailProbability: 0.1, ImageBaseURL: "https://images.local"},
		slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	p.randFloat = func() float64 { return roll }
	p.sleep = func(context.Context, time.Duration) error { return nil }
	return p
}

func statuses(ms []domain.StatusMessage) []domain.Status {
	var s []domain.Status
	for _, m := range ms {
		s = append(s, m.Status)
	}
	return s
}

func TestProcessSuccessChain(t *testing.T) {
	pub := &recPub{}
	if err := newTestProcessor(pub, 0.5).Process(context.Background(), domain.NewOrderMessage{OrderID: 7}); err != nil {
		t.Fatal(err)
	}
	want := []domain.Status{domain.StatusPlanned, domain.StatusCapturing, domain.StatusProcessing, domain.StatusReady}
	got := statuses(pub.statuses)
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if last := pub.statuses[3]; last.ImageURL != "https://images.local/7.png" || last.OrderID != 7 {
		t.Fatalf("ready message: %+v", last)
	}
}

func TestProcessFailedBranch(t *testing.T) {
	pub := &recPub{}
	if err := newTestProcessor(pub, 0.05).Process(context.Background(), domain.NewOrderMessage{OrderID: 3}); err != nil {
		t.Fatal(err)
	}
	got := statuses(pub.statuses)
	if len(got) != 3 || got[2] != domain.StatusFailed {
		t.Fatalf("got %v, want planned, capturing, failed", got)
	}
}

func TestProcessPublishErrorStopsChain(t *testing.T) {
	pub := &recPub{failAt: 2}
	err := newTestProcessor(pub, 0.5).Process(context.Background(), domain.NewOrderMessage{OrderID: 1})
	if err == nil || len(pub.statuses) != 1 {
		t.Fatalf("err=%v published=%d", err, len(pub.statuses))
	}
}

func TestDelayWithinBounds(t *testing.T) {
	p := New(&recPub{}, Config{StepMin: 2 * time.Second, StepMax: 5 * time.Second}, slog.Default(), nil)
	for range 1000 {
		if d := p.delay(); d < 2*time.Second || d > 5*time.Second {
			t.Fatalf("delay %s out of [2s, 5s]", d)
		}
	}
}
