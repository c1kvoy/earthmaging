package service

import (
	"context"
	"strings"

	"earthimaging/internal/domain"
)

type TestRepository interface {
	Greeting(ctx context.Context) (string, error)
	SaveRecord(ctx context.Context, value string) (int64, error)
}

type TestService struct {
	repo TestRepository
}

func NewTestService(repo TestRepository) *TestService {
	return &TestService{repo: repo}
}

func (s *TestService) Hello(ctx context.Context) (string, error) {
	return s.repo.Greeting(ctx)
}

func (s *TestService) SaveRecord(ctx context.Context, value string) (int64, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 1024 {
		return 0, domain.NewValidationError("value must be 1-1024 characters")
	}
	return s.repo.SaveRecord(ctx, value)
}
