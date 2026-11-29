package db

import (
	"strconv"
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
