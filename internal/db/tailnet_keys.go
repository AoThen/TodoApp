package db

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// TailnetAuthKey 内网直连（T1）的 AuthKey 池条目：管理员在 Headscale 线下创建的
// pre-auth key 按设备一次性认领下发；已认领条目保留以便审计追溯。
type TailnetAuthKey struct {
	ID                 int64      `json:"id"`
	KeyValue           string     `json:"key_value"`
	Status             string     `json:"status"` // available | claimed
	ClaimedByDeviceID  string     `json:"claimed_by_device_id,omitempty"`
	ClaimedAt          *time.Time `json:"claimed_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
}

// ClaimTailnetAuthKey 原子认领一个未用 AuthKey 并绑定到指定设备。
// 单语句 UPDATE ... RETURNING 在子查询求值时即完成认领，并发配对互不重领；
// 池空返回 ok=false（调用方据此优雅降级不下发 tailnet 配置）。
func ClaimTailnetAuthKey(deviceID string) (string, bool, error) {
	var key string
	err := DB.QueryRow(`
		UPDATE tailnet_auth_keys
		SET status = 'claimed', claimed_by_device_id = ?, claimed_at = datetime('now')
		WHERE id = (
			SELECT id FROM tailnet_auth_keys
			WHERE status = 'available'
			ORDER BY id ASC
			LIMIT 1
		)
		RETURNING key_value`, deviceID).Scan(&key)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return key, true, nil
}

// ListTailnetAuthKeys 按创建时间倒序返回池内全部条目（管理后台用）
func ListTailnetAuthKeys() ([]TailnetAuthKey, error) {
	rows, err := DB.Query(`
		SELECT id, key_value, status, claimed_by_device_id, claimed_at, created_at
		FROM tailnet_auth_keys
		ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	items := make([]TailnetAuthKey, 0)
	for rows.Next() {
		var item TailnetAuthKey
		var claimedBy sql.NullString
		var claimedAt sql.NullTime
		if err := rows.Scan(&item.ID, &item.KeyValue, &item.Status, &claimedBy, &claimedAt, &item.CreatedAt); err != nil {
			return nil, err
		}
		if claimedBy.Valid {
			item.ClaimedByDeviceID = claimedBy.String
		}
		if claimedAt.Valid {
			item.ClaimedAt = &claimedAt.Time
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// AddTailnetAuthKeys 批量录入 AuthKey：去除空白与同批重复，跳过已存在的值；
// 返回实际入库条数。单事务写入，任一条失败整体回滚。
func AddTailnetAuthKeys(keys []string) (int, error) {
	seen := make(map[string]bool, len(keys))
	uniq := make([]string, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		uniq = append(uniq, k)
	}
	if len(uniq) == 0 {
		return 0, nil
	}

	tx, err := DB.Begin()
	if err != nil {
		return 0, err
	}
	defer rollbackOnExit(tx)

	stmt, err := tx.Prepare("INSERT INTO tailnet_auth_keys (key_value, status) VALUES (?, 'available')")
	if err != nil {
		return 0, err
	}
	defer func() { _ = stmt.Close() }()

	inserted := 0
	for _, k := range uniq {
		var exists int
		if err := tx.QueryRow("SELECT COUNT(*) FROM tailnet_auth_keys WHERE key_value = ?", k).Scan(&exists); err != nil {
			return 0, fmt.Errorf("检查密钥是否已存在失败: %w", err)
		}
		if exists > 0 {
			continue
		}
		if _, err := stmt.Exec(k); err != nil {
			return 0, fmt.Errorf("录入密钥失败: %w", err)
		}
		inserted++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return inserted, nil
}

// DeleteTailnetAuthKey 删除未认领的池条目；已认领条目为下发审计记录，禁止删除。
func DeleteTailnetAuthKey(id int64) (bool, error) {
	res, err := DB.Exec("DELETE FROM tailnet_auth_keys WHERE id = ? AND status = 'available'", id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// GetTailnetControlURL 读取管理员配置的 Headscale 控制面地址（system_config 全局键）；
// 未配置返回空字符串。
func GetTailnetControlURL() (string, error) {
	var value sql.NullString
	err := DB.QueryRow("SELECT value FROM system_config WHERE key = 'tailnet_control_url'").Scan(&value)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if value.Valid {
		return strings.TrimSpace(value.String), nil
	}
	return "", nil
}
