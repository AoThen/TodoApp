package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

// ErrDeviceOwnedByOther 表示 device_id 已被其他账号占用
var ErrDeviceOwnedByOther = errors.New("设备已被其他账号占用")

// PairPendingDevice 原子认领待配对密钥并注册设备（单事务）：
// 先 DELETE 认领待配对行（is_active=0），同一事务内完成设备注册/更新并提交。
// 并发重复消费同一密钥时仅一个请求能认领成功（DELETE RowsAffected=1）；
// 注册失败（如 device_id 属于其他账号）整体回滚，待配对记录保留可重试。
// 返回 claimed=false 表示密钥已被其他请求消费（或不存在）。
// 同一 device_id 重复配对时更新原记录，但仅限本人名下设备。
func PairPendingDevice(userID int, deviceType, deviceID, pairingKey, serverURL, encryptedKey string) (bool, error) {
	tx, err := DB.Begin()
	if err != nil {
		return false, err
	}
	defer rollbackOnExit(tx)

	res, err := tx.Exec(
		// 认领时一并校验未过期：校验与认领之间过期也占用密钥（NULL 视为过期）
		"DELETE FROM devices WHERE user_id = ? AND pairing_key = ? AND is_active = 0 AND pairing_expires_at > ?",
		userID, pairingKey, time.Now().UTC(),
	)
	if err != nil {
		return false, err
	}
	claimed, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if claimed == 0 {
		return false, nil
	}

	now := time.Now().UTC()
	var existingUser int
	err = tx.QueryRow("SELECT user_id FROM devices WHERE device_id = ?", deviceID).Scan(&existingUser)
	switch {
	case err == nil:
		if existingUser != userID {
			return false, ErrDeviceOwnedByOther
		}
		if _, err := tx.Exec(
			"UPDATE devices SET device_type = ?, pairing_key = ?, server_url = ?, paired_at = ?, last_seen = ?, is_active = 1, encryption_key = ? WHERE device_id = ? AND user_id = ?",
			deviceType, pairingKey, serverURL, now, now, encryptedKey, deviceID, userID,
		); err != nil {
			return false, err
		}
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.Exec(
			"INSERT INTO devices (user_id, device_type, device_id, pairing_key, server_url, paired_at, last_seen, is_active, encryption_key) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?)",
			userID, deviceType, deviceID, pairingKey, serverURL, now, now, encryptedKey,
		); err != nil {
			return false, err
		}
	default:
		return false, err
	}

	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// GetDeviceEncryptionKeySealed 获取活动设备的加密密钥密文（KEK 封装）。
// 未找到或设备未激活时 found=false。
func GetDeviceEncryptionKeySealed(userID int, deviceID string) (string, bool, error) {
	var sealed sql.NullString
	err := DB.QueryRow(
		"SELECT encryption_key FROM devices WHERE user_id = ? AND device_id = ? AND is_active = 1",
		userID, deviceID,
	).Scan(&sealed)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !sealed.Valid || sealed.String == "" {
		return "", false, nil
	}
	return sealed.String, true, nil
}

// ValidatePairingKey 验证配对密钥是否存在
func ValidatePairingKey(userID int, pairingKey string) (bool, error) {
	var count int
	err := DB.QueryRow(
		"SELECT COUNT(*) FROM devices WHERE user_id = ? AND pairing_key = ? AND is_active = 1",
		userID, pairingKey,
	).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// GetUserDevices 获取用户的设备列表
func GetUserDevices(userID int) ([]map[string]interface{}, error) {
	query := `
		SELECT id, device_type, device_id, server_url, paired_at, last_seen, is_active
		FROM devices
		WHERE user_id = ?
		ORDER BY paired_at DESC
	`
	rows, err := DB.Query(query, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var results []map[string]interface{}
	for rows.Next() {
		var id int64
		// 待配对设备的 device_id/server_url/paired_at/last_seen 可为 NULL
		var deviceType, deviceID, serverURL sql.NullString
		var pairedAt, lastSeen sql.NullTime
		var isActive sql.NullBool

		err := rows.Scan(&id, &deviceType, &deviceID, &serverURL, &pairedAt, &lastSeen, &isActive)
		if err != nil {
			return nil, err
		}

		pairedAtStr := ""
		if pairedAt.Valid {
			pairedAtStr = pairedAt.Time.Format(time.RFC3339)
		}
		lastSeenStr := ""
		if lastSeen.Valid {
			lastSeenStr = lastSeen.Time.Format(time.RFC3339)
		}

		results = append(results, map[string]interface{}{
			"id":          id,
			"device_type": deviceType.String,
			"device_id":   deviceID.String,
			"server_url":  serverURL.String,
			"paired_at":   pairedAtStr,
			"last_seen":   lastSeenStr,
			"is_active":   isActive.Bool,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// RegeneratePairingKey 重新生成设备配对密钥
func RegeneratePairingKey(deviceID string, newKey string) error {
	_, err := DB.Exec(
		"UPDATE devices SET pairing_key = ? WHERE device_id = ?",
		newKey, deviceID,
	)
	return err
}

// RevokeDevice 撤销设备
func RevokeDevice(deviceID string) error {
	_, err := DB.Exec(
		"UPDATE devices SET is_active = 0 WHERE device_id = ?",
		deviceID,
	)
	return err
}

// GetDeviceInfoByDeviceID 根据device_id获取设备信息
func GetDeviceInfoByDeviceID(deviceID string) (int, string, string, bool, error) {
	var userID int
	var serverURL string
	var lastSeen time.Time
	var isActive bool

	err := DB.QueryRow(
		"SELECT user_id, server_url, last_seen, is_active FROM devices WHERE device_id = ?",
		deviceID,
	).Scan(&userID, &serverURL, &lastSeen, &isActive)

	return userID, serverURL, lastSeen.Format(time.RFC3339), isActive, err
}

// GetDeviceTypeByDeviceID 返回设备类型（用于重新生成配对码时沿用）
func GetDeviceTypeByDeviceID(deviceID string) (string, error) {
	var deviceType sql.NullString
	err := DB.QueryRow("SELECT device_type FROM devices WHERE device_id = ?", deviceID).Scan(&deviceType)
	return deviceType.String, err
}

// GeneratePairingKey 生成64字符随机配对密钥
func GeneratePairingKey() (string, error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

// CreatePendingPairing 创建待确认的配对密钥
func CreatePendingPairing(userID int, deviceType string) (string, string, error) {
	key, err := GeneratePairingKey()
	if err != nil {
		return "", "", err
	}

	expiresAt := time.Now().Add(5 * time.Minute).UTC()

	_, err = DB.Exec(
		"INSERT INTO devices (user_id, device_type, pairing_key, server_url, paired_at, last_seen, is_active, pairing_expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		userID, deviceType, key, "", time.Now().UTC(), time.Now().UTC(), false, expiresAt,
	)
	if err != nil {
		return "", "", err
	}

	return key, expiresAt.Format(time.RFC3339), nil
}

// ValidatePendingPairing 校验待配对密钥：返回记录是否存在以及是否已过期。
// 仅匹配 is_active=0 的待配对行；存量行无过期时间（NULL）时按已过期处理。
func ValidatePendingPairing(userID int, pairingKey string) (exists bool, expired bool, err error) {
	var expiresAt sql.NullTime
	err = DB.QueryRow(
		"SELECT pairing_expires_at FROM devices WHERE user_id = ? AND pairing_key = ? AND is_active = 0",
		userID, pairingKey,
	).Scan(&expiresAt)
	if err == sql.ErrNoRows {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if !expiresAt.Valid {
		return true, true, nil
	}
	return true, !time.Now().UTC().Before(expiresAt.Time), nil
}

// DeleteExpiredPendingPairings 清理指定用户已过期的待配对记录，防止 devices 表堆积垃圾行。
// 存量行无过期时间（NULL）时按已过期处理，与 ValidatePendingPairing 的校验语义一致。
func DeleteExpiredPendingPairings(userID int) error {
	_, err := DB.Exec(
		"DELETE FROM devices WHERE user_id = ? AND is_active = 0 AND (pairing_expires_at IS NULL OR pairing_expires_at < ?)",
		userID, time.Now().UTC(),
	)
	return err
}
