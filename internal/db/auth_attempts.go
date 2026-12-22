package db

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// IsAccountLocked 检查账户是否被锁定
func IsAccountLocked(email string) (bool, time.Time, error) {
	var lockedUntil sql.NullTime
	err := DB.QueryRow("SELECT locked_until FROM users WHERE email = ?", email).Scan(&lockedUntil)
	if err != nil {
		return false, time.Time{}, err
	}
	if lockedUntil.Valid && lockedUntil.Time.After(time.Now()) {
		return true, lockedUntil.Time, nil
	}
	return false, time.Time{}, nil
}

// IsAccountLockedByUserID 按用户 ID 检查账户是否被锁定
// 刷新令牌的 claims 不含邮箱，刷新换发路径需按用户 ID 校验锁定状态
func IsAccountLockedByUserID(userID string) (bool, time.Time, error) {
	var lockedUntil sql.NullTime
	err := DB.QueryRow("SELECT locked_until FROM users WHERE id = ?", userID).Scan(&lockedUntil)
	if err != nil {
		return false, time.Time{}, err
	}
	if lockedUntil.Valid && lockedUntil.Time.After(time.Now()) {
		return true, lockedUntil.Time, nil
	}
	return false, time.Time{}, nil
}

// RecordFailedLogin 记录失败的登录尝试
// maxAttempts：允许的最大失败次数（达到即锁定）；lockout：锁定时长
// 锁定期间不再延长 locked_until：否则持续的失败尝试会把锁定无限推后，
// 合法用户与受害者都无法在原定时长后解锁（锁定 DoS）。锁定过期后才重新武装。
// 过期后先清零 failed_attempts 再计数：残留计数会使"失败+1 >= 阈值"恒成立，
// 攻击者每锁定周期仅需 1 次失败即可无限续锁；清零后需重新累积 maxAttempts 次
// 才能再次武装锁定，攻击成本提高 maxAttempts 倍，且单 IP 场景被 IP 维度限流压制。
func RecordFailedLogin(email string, maxAttempts int, lockout time.Duration) error {
	lockoutModifier := fmt.Sprintf("+%d seconds", int(lockout.Seconds()))
	// 两条 UPDATE 同事务：避免并发请求交错读到中途状态导致计数异常
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer rollbackOnExit(tx)
	// 上一步锁定已过期：清零计数并置空 locked_until（一次性消费过期标记，
	// 否则每轮失败都会命中本条件再次清零，计数永远停在 1 而无法重新武装），
	// 使下一次锁定必须重新累积满阈值
	if _, err := tx.Exec(
		"UPDATE users SET failed_attempts = 0, locked_until = NULL WHERE email = ? AND locked_until IS NOT NULL AND datetime(locked_until) <= datetime('now')",
		email); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE users
		SET failed_attempts = COALESCE(failed_attempts, 0) + 1,
		    locked_until = CASE
		        WHEN COALESCE(failed_attempts, 0) + 1 >= ?
		            AND (locked_until IS NULL OR datetime(locked_until) <= datetime('now'))
		        THEN datetime('now', ?)
		        ELSE locked_until
		    END
		WHERE email = ?
	`, maxAttempts, lockoutModifier, email); err != nil {
		return err
	}
	return tx.Commit()
}

// ResetFailedLogin 在成功登录后重置失败次数
func ResetFailedLogin(email string) error {
	_, err := DB.Exec("UPDATE users SET failed_attempts = 0, locked_until = NULL WHERE email = ?", email)
	return err
}

// LogLoginAttempt 记录登录尝试
func LogLoginAttempt(email, ip string, success bool) error {
	_, err := DB.Exec("INSERT INTO login_logs (email, ip_address, success, timestamp) VALUES (?, ?, ?, ?)",
		email, ip, success, time.Now().UTC())
	return err
}

// GetFailedAttemptsCount 获取失败的登录尝试次数
func GetFailedAttemptsCount(email string) (int, error) {
	var count int
	err := DB.QueryRow("SELECT COALESCE(failed_attempts, 0) FROM users WHERE email = ?", email).Scan(&count)
	if err != nil {
		return 0, err
	}
	return count, nil
}

// ValidateUserCredentials 验证用户邮箱和密码
// 使用 bcrypt 比较哈希密码，包含账户锁定检查
func ValidateUserCredentials(email, password string) (userID, passwordHash string, err error) {

	// 检查账户是否被锁定
	locked, lockedUntil, err := IsAccountLocked(email)
	if err == nil && locked {
		return "", "", fmt.Errorf("账户已被锁定，将在 %s 后解锁", lockedUntil.Format("2006-01-02 15:04:05"))
	}

	err = DB.QueryRow("SELECT id, password_hash FROM users WHERE email = ?", email).Scan(&userID, &passwordHash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// 用户不存在也执行一次同等成本的 bcrypt 比较，对齐响应时间
			_ = bcrypt.CompareHashAndPassword([]byte(dummyPasswordHash), []byte(password))
			return "", "", fmt.Errorf("用户不存在")
		}
		return "", "", err
	}

	// 使用 bcrypt 比较哈希密码
	err = bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password))
	if err != nil {
		return "", "", fmt.Errorf("密码错误")
	}

	return userID, passwordHash, nil
}

// GetUserByID 根据 ID 获取用户信息
func GetUserByID(userID string) (map[string]interface{}, error) {
	var id int64
	var email string
	var mustChange bool
	var createdAt, updatedAt string

	err := DB.QueryRow("SELECT id, email, must_change_password, created_at, updated_at FROM users WHERE id = ?", userID).Scan(&id, &email, &mustChange, &createdAt, &updatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("用户不存在")
		}
		return nil, err
	}

	return map[string]interface{}{
		"id":                   id,
		"email":                email,
		"must_change_password": mustChange,
		"created_at":           createdAt,
		"updated_at":           updatedAt,
	}, nil
}

// GetUserEmail 获取用户邮箱
func GetUserEmail(userID int64) (string, error) {
	var email string
	err := DB.QueryRow("SELECT email FROM users WHERE id = ?", userID).Scan(&email)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", fmt.Errorf("用户不存在")
		}
		return "", err
	}
	return email, nil
}

// MustChangePassword 返回用户的强制改密标记（管理员建号/重置密码时置位）
func MustChangePassword(userID string) (bool, error) {
	var must bool
	err := DB.QueryRow("SELECT must_change_password FROM users WHERE id = ?", userID).Scan(&must)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, fmt.Errorf("用户不存在")
		}
		return false, err
	}
	return must, nil
}
