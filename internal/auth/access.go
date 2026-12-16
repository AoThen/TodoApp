package auth

import (
	"context"
	"database/sql"
	"errors"

	"todoapp/internal/db"
)

var ErrInvalidAccess = errors.New("访问凭证无效")

// ValidateAccess checks the same account and revocation state for HTTP and WebSocket.
func ValidateAccess(ctx context.Context, token string) (*Claims, string, error) {
	claims, err := ValidateToken(token)
	if err != nil || claims.TokenType != "access" || claims.IssuedAt == nil || claims.ExpiresAt == nil {
		return nil, "", ErrInvalidAccess
	}
	role, valid, err := db.CheckAccess(ctx, claims.UserID, claims.IssuedAt.Time, token)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !valid) {
		return nil, "", ErrInvalidAccess
	}
	if err != nil {
		return nil, "", err
	}
	return claims, role, nil
}
