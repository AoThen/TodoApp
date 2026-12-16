package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrRefreshRejected = errors.New("刷新令牌无效")
var ErrAccountLocked = errors.New("账户已被锁定")

// SaveLoginSession persists tokens only if the verified password hash is still current.
func SaveLoginSession(ctx context.Context, userID, verifiedHash, token string, expiresAt time.Time) (bool, error) {
	result, err := DB.ExecContext(ctx, `INSERT INTO tokens (user_id, access_token, refresh_token, expires_at, revoked)
		SELECT id, NULL, ?, ?, 0 FROM users WHERE id = ? AND password_hash = ?
		AND (locked_until IS NULL OR locked_until <= ?)`, hashToken(token), expiresAt.UTC(), userID, verifiedHash, time.Now().UTC())
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

// RotateRefreshToken lets SQLite serialize token rotation with password resets and account locks.
func RotateRefreshToken(ctx context.Context, userID, oldToken, newToken string, issuedAt, expiresAt time.Time) error {
	tx, err := DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackOnExit(tx)

	now := time.Now().UTC()
	// Take the write lock before reading account state. A read followed by a write
	// can otherwise fail to upgrade its SQLite snapshot under concurrent refreshes.
	result, err := tx.ExecContext(ctx, `UPDATE tokens SET revoked = 1
		WHERE user_id = ? AND refresh_token = ? AND revoked = 0 AND expires_at > ?`, userID, hashToken(oldToken), now)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return ErrRefreshRejected
	}
	var lockedUntil, validBefore sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT locked_until, token_valid_before FROM users WHERE id = ?`, userID).
		Scan(&lockedUntil, &validBefore)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRefreshRejected
	}
	if err != nil {
		return err
	}
	if validBefore.Valid && issuedAt.Before(validBefore.Time) {
		return ErrRefreshRejected
	}
	if lockedUntil.Valid && lockedUntil.Time.After(time.Now()) {
		return ErrAccountLocked
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tokens (user_id, access_token, refresh_token, expires_at, revoked)
		VALUES (?, NULL, ?, ?, 0)`, userID, hashToken(newToken), expiresAt.UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

// RevokeSessionTokens persists both parts of logout or neither.
func RevokeSessionTokens(ctx context.Context, userID, accessToken, refreshToken string, expiresAt time.Time) error {
	tx, err := DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackOnExit(tx)
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO token_blacklist (token_hash, expires_at) VALUES (?, ?)`,
		hashToken(accessToken), expiresAt.UTC()); err != nil {
		return err
	}
	if refreshToken != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE tokens SET revoked = 1 WHERE user_id = ? AND refresh_token = ?`,
			userID, hashToken(refreshToken)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
