package db

import (
	"testing"
	"time"
)

// TestPairingExpiryLifecycle 验证待配对密钥的存在性/过期校验与过期清理
func TestPairingExpiryLifecycle(t *testing.T) {
	setupTestDB(t)

	userID := int(createTestUser(t, "pair@test.com", "user"))

	key, expiresAt, err := CreatePendingPairing(userID, "android")
	if err != nil {
		t.Fatalf("创建待配对密钥失败: %v", err)
	}
	if len(key) != 64 {
		t.Errorf("配对密钥应为 64 字符 hex，got %d", len(key))
	}

	expTime, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		t.Fatalf("过期时间应为 RFC3339 格式: %v", err)
	}
	if diff := time.Until(expTime); diff < 4*time.Minute || diff > 6*time.Minute {
		t.Errorf("过期时间应在约 5 分钟后，got %v", diff)
	}

	// 新签发的密钥：存在且未过期
	exists, expired, err := ValidatePendingPairing(userID, key)
	if err != nil || !exists || expired {
		t.Fatalf("新签发的配对密钥应存在且未过期，got exists=%v expired=%v err=%v", exists, expired, err)
	}

	// 篡改过期时间为过去：应判定过期
	past := time.Now().UTC().Add(-time.Minute)
	if _, err := DB.Exec("UPDATE devices SET pairing_expires_at = ? WHERE pairing_key = ?", past, key); err != nil {
		t.Fatalf("更新过期时间失败: %v", err)
	}
	exists, expired, err = ValidatePendingPairing(userID, key)
	if err != nil || !exists || !expired {
		t.Fatalf("过期密钥应判定为已过期，got exists=%v expired=%v err=%v", exists, expired, err)
	}

	// 过期记录应被清理
	if err := DeleteExpiredPendingPairings(userID); err != nil {
		t.Fatalf("清理过期记录失败: %v", err)
	}
	exists, _, err = ValidatePendingPairing(userID, key)
	if err != nil || exists {
		t.Fatalf("清理后密钥应不存在，got exists=%v err=%v", exists, err)
	}

	// 伪造密钥：不存在，校验不通过
	if exists, _, _ = ValidatePendingPairing(userID, "forged-key"); exists {
		t.Error("伪造密钥不应通过校验")
	}

	// 存量行无过期时间（NULL）：按已过期处理，且应被清理
	if _, err := DB.Exec(
		"INSERT INTO devices (user_id, device_type, pairing_key, server_url, paired_at, last_seen, is_active) VALUES (?, 'web', 'legacy-key', '', ?, ?, 0)",
		userID, time.Now().UTC(), time.Now().UTC(),
	); err != nil {
		t.Fatalf("插入存量待配对行失败: %v", err)
	}
	exists, expired, err = ValidatePendingPairing(userID, "legacy-key")
	if err != nil || !exists || !expired {
		t.Fatalf("无过期时间的存量行应按已过期处理，got exists=%v expired=%v err=%v", exists, expired, err)
	}
	if err := DeleteExpiredPendingPairings(userID); err != nil {
		t.Fatalf("清理存量行失败: %v", err)
	}
	if exists, _, _ = ValidatePendingPairing(userID, "legacy-key"); exists {
		t.Error("无过期时间的存量行应被清理")
	}
}

// TestPairPendingDeviceClaimsOnce 验证配对密钥原子消费：同一密钥只能认领一次；
// 注册失败整体回滚时待配对记录保留可重试；过期密钥不可认领
func TestPairPendingDeviceClaimsOnce(t *testing.T) {
	setupTestDB(t)
	userID := int(createTestUser(t, "pair-a@example.com", "user"))
	otherID := int(createTestUser(t, "pair-b@example.com", "user"))

	key, _, err := CreatePendingPairing(userID, "android")
	if err != nil {
		t.Fatalf("创建待配对密钥失败: %v", err)
	}
	claimed, err := PairPendingDevice(userID, "android", "dev-1", key, "https://example.com", "sealed")
	if err != nil || !claimed {
		t.Fatalf("首次认领应成功，got claimed=%v err=%v", claimed, err)
	}
	// 同一密钥再次认领失败（已被消费）
	claimed, err = PairPendingDevice(userID, "android", "dev-2", key, "https://example.com", "sealed")
	if err != nil || claimed {
		t.Fatalf("重复认领应失败，got claimed=%v err=%v", claimed, err)
	}

	// 其他账号先占用 dev-shared，随后用户 A 认领密钥时因设备归属冲突回滚：
	// 待配对记录应保留可重试
	otherKey, _, err := CreatePendingPairing(otherID, "android")
	if err != nil {
		t.Fatalf("创建待配对密钥失败: %v", err)
	}
	if claimed, err := PairPendingDevice(otherID, "android", "dev-shared", otherKey, "https://example.com", "sealed"); err != nil || !claimed {
		t.Fatalf("占用设备失败，got claimed=%v err=%v", claimed, err)
	}
	key2, _, err := CreatePendingPairing(userID, "android")
	if err != nil {
		t.Fatalf("创建待配对密钥失败: %v", err)
	}
	claimed, err = PairPendingDevice(userID, "android", "dev-shared", key2, "https://example.com", "sealed")
	if err == nil || claimed {
		t.Fatalf("device_id 所有权冲突应报错并回滚，got claimed=%v err=%v", claimed, err)
	}
	if exists, _, err := ValidatePendingPairing(userID, key2); err != nil || !exists {
		t.Fatalf("回滚后待配对记录应保留，got exists=%v err=%v", exists, err)
	}
	if claimed, err := PairPendingDevice(userID, "android", "dev-own", key2, "https://example.com", "sealed"); err != nil || !claimed {
		t.Fatalf("回滚后重试应成功，got claimed=%v err=%v", claimed, err)
	}

	// 过期密钥不可认领，且记录不被消费（交由过期清理处理）
	keyExp, _, err := CreatePendingPairing(userID, "android")
	if err != nil {
		t.Fatalf("创建待配对密钥失败: %v", err)
	}
	if _, err := DB.Exec("UPDATE devices SET pairing_expires_at = ? WHERE pairing_key = ?", time.Now().UTC().Add(-time.Minute), keyExp); err != nil {
		t.Fatalf("更新过期时间失败: %v", err)
	}
	claimed, err = PairPendingDevice(userID, "android", "dev-exp", keyExp, "https://example.com", "sealed")
	if err != nil || claimed {
		t.Fatalf("过期密钥不应可认领，got claimed=%v err=%v", claimed, err)
	}
}
