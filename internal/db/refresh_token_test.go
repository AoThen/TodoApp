package db

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"
)

// TestRefreshTokenStoredHashed 验证现行会话路径（SaveLoginSession/RotateRefreshToken）
// 的摘要落库与一次性轮换语义：明文不落库，旧令牌轮换后不可重放。
func TestRefreshTokenStoredHashed(t *testing.T) {
	setupTestDB(t)
	t.Cleanup(func() { _ = CloseDB() })
	DB.SetMaxOpenConns(1)
	id := createTestUser(t, "refresh-hash@test.local", "user")
	uid, verifiedHash, err := ValidateUserCredentials("refresh-hash@test.local", "StrongP@ss123")
	if err != nil {
		t.Fatal(err)
	}
	if uid != strconv.FormatInt(id, 10) {
		t.Fatalf("测试用户身份不一致: uid=%s id=%d", uid, id)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	const token = "refresh-jwt-abc"
	exp := now.Add(time.Hour)
	saved, err := SaveLoginSession(ctx, uid, verifiedHash, token, exp)
	if err != nil || !saved {
		t.Fatalf("保存登录会话失败: saved=%v err=%v", saved, err)
	}

	var stored string
	if err := DB.QueryRow("SELECT refresh_token FROM tokens ORDER BY id DESC LIMIT 1").Scan(&stored); err != nil {
		t.Fatalf("查询存储值失败: %v", err)
	}
	if stored == token {
		t.Fatal("刷新令牌不应以明文落库")
	}
	if stored != hashToken(token) {
		t.Fatalf("存储值应为 SHA-256 摘要, 实际=%s", stored)
	}

	// 首次轮换成功，旧令牌重放被拒
	if err := RotateRefreshToken(ctx, uid, token, "rotated-refresh", now, exp); err != nil {
		t.Fatalf("首次轮换应成功: %v", err)
	}
	if err := RotateRefreshToken(ctx, uid, token, "replay-refresh", now, exp); !errors.Is(err, ErrRefreshRejected) {
		t.Fatalf("旧令牌重放应被拒: err=%v", err)
	}
}

func TestPasswordResetSerializesWithRotation(t *testing.T) {
	setupTestDB(t)
	t.Cleanup(func() { _ = CloseDB() })
	DB.SetMaxOpenConns(1) // the test database is connection-local
	id := createTestUser(t, "rotation-reset@test.local", "user")
	uid, verifiedHash, err := ValidateUserCredentials("rotation-reset@test.local", "StrongP@ss123")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	saved, err := SaveLoginSession(ctx, uid, verifiedHash, "old-refresh", now.Add(time.Hour))
	if err != nil || !saved {
		t.Fatalf("播种登录会话失败: saved=%v err=%v", saved, err)
	}
	var wg sync.WaitGroup
	var rotateErr, resetErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		rotateErr = RotateRefreshToken(ctx, uid, "old-refresh", "replacement-refresh", now, now.Add(time.Hour))
	}()
	go func() {
		defer wg.Done()
		resetErr = ResetUserPassword(id, "New-Strong-Pass!73")
	}()
	wg.Wait()
	if resetErr != nil || (rotateErr != nil && !errors.Is(rotateErr, ErrRefreshRejected)) {
		t.Fatalf("reset=%v, rotation=%v", resetErr, rotateErr)
	}
	// 密码重置后两枚令牌均不应存在未撤销行（重置在同一事务内清表）
	var active int
	if err := DB.QueryRow(
		"SELECT COUNT(*) FROM tokens WHERE user_id = ? AND refresh_token IN (?, ?) AND revoked = 0",
		uid, hashToken("old-refresh"), hashToken("replacement-refresh"),
	).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 0 {
		t.Fatalf("refresh token survived password reset: active=%d", active)
	}
	if saved, err := SaveLoginSession(ctx, uid, verifiedHash, "stale-login", now.Add(time.Hour)); err != nil || saved {
		t.Fatalf("login using pre-reset proof must not issue a session: saved=%v, err=%v", saved, err)
	}
}
