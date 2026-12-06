package service

import (
	"context"
	"errors"

	"minigo/internal/domain/entity"
	apperrors "minigo/internal/domain/errors"
	"minigo/internal/domain/repository"
	"minigo/internal/infrastructure/auth"
	"minigo/internal/infrastructure/config"
)

// AuthService provides authentication operations.
type AuthService struct {
	userRepo repository.UserRepository
}

func NewAuthService(users repository.UserRepository) *AuthService {
	return &AuthService{userRepo: users}
}

// Login validates credentials and returns a JWT.
func (s *AuthService) Login(ctx context.Context, phone, password string) (string, error) {
	invalidCredentials := apperrors.NewAuthError(ErrInvalidCredentials.Code, ErrInvalidCredentials.Message)
	user, err := s.userRepo.GetByPhone(ctx, phone)
	if err != nil {
		if errors.Is(err, apperrors.ErrResourceNotFound) || errors.Is(err, ErrUserNotFound) {
			return "", invalidCredentials
		}
		return "", err
	}
	if user == nil || user.DeletedAt != nil {
		return "", invalidCredentials
	}
	if err := user.CheckPassword(password); err != nil {
		return "", invalidCredentials
	}
	if user.Status != entity.StatusNormal {
		return "", apperrors.NewAuthError(ErrUserDisabled.Code, ErrUserDisabled.Message)
	}

	// The current user model has no administrator role to elevate from.
	return auth.GenerateToken(user.ID, entity.RoleUser, config.GetJWTExpireDuration())
}
