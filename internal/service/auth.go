package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"

	"earthimaging/internal/domain"
)

type UserRepository interface {
	Create(ctx context.Context, login, passwordHash string) (int64, error)
	GetByLogin(ctx context.Context, login string) (domain.User, error)
}

var loginRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,32}$`)

const (
	minPasswordLen = 6
	maxPasswordLen = 72 // предел bcrypt
)

type AuthService struct {
	users      UserRepository
	secret     []byte
	ttl        time.Duration
	bcryptCost int
	dummyHash  []byte
	now        func() time.Time
}

func NewAuthService(users UserRepository, secret string, ttl time.Duration, bcryptCost int) *AuthService {
	// хеш-заглушка: при несуществующем логине всё равно тратим время на bcrypt,
	// чтобы по времени ответа нельзя было перебирать логины
	dummy, _ := bcrypt.GenerateFromPassword([]byte("dummy-password"), bcryptCost)
	return &AuthService{
		users:      users,
		secret:     []byte(secret),
		ttl:        ttl,
		bcryptCost: bcryptCost,
		dummyHash:  dummy,
		now:        time.Now,
	}
}

func (s *AuthService) Register(ctx context.Context, login, password string) (int64, error) {
	if !loginRe.MatchString(login) {
		return 0, domain.NewValidationError("login must be 3-32 characters: latin letters, digits, _ . -")
	}
	if len(password) < minPasswordLen || len(password) > maxPasswordLen {
		return 0, domain.NewValidationError("password must be %d-%d bytes", minPasswordLen, maxPasswordLen)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.bcryptCost)
	if err != nil {
		return 0, fmt.Errorf("hash password: %w", err)
	}
	return s.users.Create(ctx, login, string(hash))
}

func (s *AuthService) Login(ctx context.Context, login, password string) (string, int64, error) {
	if login == "" || password == "" {
		return "", 0, domain.NewValidationError("login and password are required")
	}
	u, err := s.users.GetByLogin(ctx, login)
	if errors.Is(err, domain.ErrNotFound) {
		bcrypt.CompareHashAndPassword(s.dummyHash, []byte(password)) //nolint:errcheck
		return "", 0, domain.ErrInvalidCredentials
	}
	if err != nil {
		return "", 0, err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		return "", 0, domain.ErrInvalidCredentials
	}

	now := s.now()
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Subject:   strconv.FormatInt(u.ID, 10),
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(s.ttl)),
	})
	signed, err := token.SignedString(s.secret)
	if err != nil {
		return "", 0, fmt.Errorf("sign token: %w", err)
	}
	return signed, u.ID, nil
}

// ParseToken проверяет подпись и exp, возвращает user_id из sub.
func (s *AuthService) ParseToken(tokenStr string) (int64, error) {
	claims := &jwt.RegisteredClaims{}
	_, err := jwt.ParseWithClaims(tokenStr, claims,
		func(*jwt.Token) (any, error) { return s.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(s.now),
	)
	if err != nil {
		return 0, domain.ErrUnauthorized
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil || id <= 0 {
		return 0, domain.ErrUnauthorized
	}
	return id, nil
}
