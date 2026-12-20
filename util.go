package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
)

// randomString 生成密码学安全的随机字符串（hex 编码），用于 local_id 冲突副本后缀。
// 随机源失败直接返回错误，不降级为可预测的时间戳源
func randomString(length int) (string, error) {
	b := make([]byte, (length+1)/2)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("生成随机数失败: %w", err)
	}
	return hex.EncodeToString(b)[:length], nil
}

// ============ Admin Handlers ============

type adminCreateUserRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

type adminUpdateUserRequest struct {
	Email string `json:"email"`
	Role  string `json:"role"`
}

type adminResetPasswordRequest struct {
	NewPassword string `json:"new_password"`
}

type adminLockUserRequest struct {
	DurationMinutes int `json:"duration_minutes"`
}

type adminConfigRequest struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	Description string `json:"description"`
}

func toInt(s string) int {
	i, _ := strconv.Atoi(s)
	return i
}

// ============ Notification Handlers ============

type notificationCreateRequest struct {
	Type      string  `json:"type"` // system_error, sync_failed, maintenance, etc.
	Title     string  `json:"title"`
	Content   string  `json:"content"`
	Priority  string  `json:"priority"`   // urgent, high, normal, low
	ExpiresAt *string `json:"expires_at"` // Optional: ISO 8601 format
}
