package db

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"
)

// TestRefreshTokenStoredHashed 验证刷新令牌以 SHA-256 摘要落库：
// 数据库中不出现明文，且明文仍可通过校验、可一次性认领。
func TestRefreshTokenStoredHashed(t *testing.T) {
	setupTestDB(t)
	uid := strconv.FormatInt(createTestUser(t, "{{EMAIL_rt1}}", "user"), 10)

	token := "refresh-jwt-abc"
	exp := time.Now().Add(time.Hour).UTC()
	if err := SaveRefreshToken(uid, token, exp); err != nil {
		t.Fatalf("保存刷新令牌失败: %v", err)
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

	ok, err := ValidateRefreshToken(uid, token)
	if err != nil || !ok {
		t.Fatalf("明文令牌应校验通过: ok=%v err=%v", ok, err)
	}

	consumed, err := ConsumeRefreshToken(uid, token)
	if err != nil || !consumed {
		t.Fatalf("首次认领应成功: consumed=%v err=%v", consumed, err)
	}
	consumedAgain, err := ConsumeRefreshToken(uid, token)
	if err != nil || consumedAgain {
		t.Fatalf("已撤销令牌二次认领应失败: consumed=%v err=%v", consumedAgain, err)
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
	if err := SaveRefreshToken(uid, "old-refresh", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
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
	for _, token := range []string{"old-refresh", "replacement-refresh"} {
		if valid, err := ValidateRefreshToken(uid, token); err != nil || valid {
			t.Fatalf("refresh token survived password reset: valid=%v, err=%v", valid, err)
		}
	}
	if saved, err := SaveLoginSession(ctx, uid, verifiedHash, "stale-login", now.Add(time.Hour)); err != nil || saved {
		t.Fatalf("login using pre-reset proof must not issue a session: saved=%v, err=%v", saved, err)
	}
}
