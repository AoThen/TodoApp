package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/bcrypt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"todoapp/internal/validator"
)

// ErrConflict 乐观锁冲突：更新时 server_version 与预期不符（已被并发修改）
var ErrConflict = errors.New("版本冲突：任务已被其他请求修改")

var DB *sql.DB

// rollbackOnExit 事务兜底回滚：提交成功后 Rollback 返回 sql.ErrTxDone，属正常情况不记日志
func rollbackOnExit(tx *sql.Tx) {
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			log.Printf("事务回滚失败: %v", err)
		}
	}()
}

// dummyPasswordHash 用户不存在时执行的哑 bcrypt 比较：
// 让"账号不存在"与"密码错误"两条路径耗时一致，防响应时间枚举账号
var dummyPasswordHash = func() string {
	h, err := bcrypt.GenerateFromPassword([]byte("todoapp-timing-equalizer"), 12)
	if err != nil {
		// 兜底串须为合法 60 字符 bcrypt 哈希形态（$2a$12$ + 53 字符），
		// 否则 CompareHashAndPassword 立即返回错误、计时对齐失效
		return "$2a$12$00000000000000000000000000000000000000000000000000000"
	}
	return string(h)
}()

// InitDB initializes the SQLite database and creates core tables if not existing.
func InitDB(dataSourceName string) error {
	// WAL 模式下并发写会遇到 SQLITE_BUSY：busy_timeout 让写操作短暂等待而非立即失败。
	// 三个连接级 PRAGMA 走 DSN 参数而非 Exec：Exec 只作用于池中一条连接，
	// 池内其他连接仍回落默认值（synchronous=FULL、foreign_keys=off）。
	// foreign_keys=on 使建表语句中的 FOREIGN KEY 约束实际生效（防孤儿行）；
	// 存量孤儿行由 v2 迁移一次性清理。
	// 逐项判存补齐：运维自定义 DSN 只带其中一项时其余两项仍应生效
	for _, param := range []string{"_busy_timeout=5000", "_journal_mode=WAL", "_synchronous=NORMAL", "_foreign_keys=on"} {
		name := strings.SplitN(param, "=", 2)[0]
		if strings.Contains(dataSourceName, name) {
			continue
		}
		if strings.Contains(dataSourceName, "?") {
			dataSourceName += "&" + param
		} else {
			dataSourceName += "?" + param
		}
	}
	var err error
	DB, err = sql.Open("sqlite3", dataSourceName)
	if err != nil {
		return err
	}

	// Configure connection pool
	DB.SetMaxOpenConns(25)
	DB.SetMaxIdleConns(5)
	DB.SetConnMaxLifetime(5 * time.Minute)

	// Create tables
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS users (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            email TEXT UNIQUE,
            password_hash TEXT,
            role TEXT DEFAULT 'user',
            failed_attempts INTEGER DEFAULT 0,
            locked_until DATETIME,
            must_change_password BOOLEAN DEFAULT 0,
            created_at DATETIME,
            updated_at DATETIME,
            token_valid_before DATETIME
        );`,
		`CREATE TABLE IF NOT EXISTS admin_logs (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            admin_id INTEGER,
            admin_email TEXT,
            action TEXT,
            target_user_id INTEGER,
            target_email TEXT,
            details TEXT,
            ip_address TEXT,
            timestamp DATETIME,
            FOREIGN KEY(admin_id) REFERENCES users(id)
        );`,
		`CREATE TABLE IF NOT EXISTS system_config (
            key TEXT PRIMARY KEY,
            value TEXT,
            description TEXT,
            updated_at DATETIME,
            updated_by INTEGER
        );`,
		// login_logs 是审计表：不对 users 建外键——否则"邮箱不存在"的失败登录
		// 无法入审计日志，且修改用户邮箱会因外键冲突失败
		`CREATE TABLE IF NOT EXISTS login_logs (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            email TEXT,
            ip_address TEXT,
            success BOOLEAN,
            timestamp DATETIME
        );`,
		`CREATE TABLE IF NOT EXISTS tokens (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            user_id INTEGER,
            access_token TEXT,
            refresh_token TEXT,
            expires_at DATETIME,
            revoked BOOLEAN,
            FOREIGN KEY(user_id) REFERENCES users(id)
        );`,
		`CREATE TABLE IF NOT EXISTS token_blacklist (
            token_hash TEXT PRIMARY KEY,
            expires_at DATETIME
        );`,
		`CREATE TABLE IF NOT EXISTS tasks (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            user_id INTEGER,
            local_id TEXT,
            server_version INTEGER,
            title TEXT,
            description TEXT,
            status TEXT,
            priority TEXT,
            due_at DATETIME,
            created_at DATETIME,
            updated_at DATETIME,
            completed_at DATETIME,
            is_deleted BOOLEAN DEFAULT 0,
            last_modified DATETIME,
            change_seq INTEGER NOT NULL DEFAULT 0,
            sort_order REAL DEFAULT 0,
            recurrence_type TEXT DEFAULT '',
            recurrence_series_id TEXT DEFAULT '',
            FOREIGN KEY(user_id) REFERENCES users(id)
        );`,
		`CREATE TABLE IF NOT EXISTS delta_queue (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            local_id TEXT,
            op TEXT,
            payload TEXT,
            client_version INTEGER,
            timestamp DATETIME
        );`,
		`CREATE TABLE IF NOT EXISTS sync_meta (
            user_id INTEGER PRIMARY KEY,
            last_sync_at DATETIME,
            last_server_version INTEGER,
            last_change_seq INTEGER NOT NULL DEFAULT 0,
            FOREIGN KEY(user_id) REFERENCES users(id)
        );`,
		`CREATE TABLE IF NOT EXISTS conflicts (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            user_id INTEGER,
            local_id TEXT,
            server_id INTEGER,
            reason TEXT,
            options TEXT,
            created_at DATETIME
        );`,
		`CREATE TABLE IF NOT EXISTS devices (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            user_id INTEGER,
            device_type TEXT,
            device_id TEXT UNIQUE,
            pairing_key TEXT,
            server_url TEXT,
            paired_at DATETIME,
            last_seen DATETIME,
            is_active BOOLEAN DEFAULT 1,
            pairing_expires_at DATETIME,
            encryption_key TEXT,
            FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE
        );`,
		`CREATE TABLE IF NOT EXISTS deleted_tasks (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            task_id INTEGER,
            user_id INTEGER,
            task_data TEXT,
            deleted_at DATETIME,
            is_restorable BOOLEAN DEFAULT 1,
            FOREIGN KEY(user_id) REFERENCES users(id)
        );`,
		// Indexes for performance
		`CREATE INDEX IF NOT EXISTS idx_tasks_user_id ON tasks(user_id);`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_server_version ON tasks(server_version);`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status);`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_last_modified ON tasks(last_modified);`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_is_deleted ON tasks(is_deleted);`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_local_id ON tasks(local_id);`,
		`CREATE INDEX IF NOT EXISTS idx_tokens_user_id ON tokens(user_id);`,
		`CREATE INDEX IF NOT EXISTS idx_tokens_expires_at ON tokens(expires_at);`,
		`CREATE INDEX IF NOT EXISTS idx_token_blacklist_expires_at ON token_blacklist(expires_at);`,
		`CREATE INDEX IF NOT EXISTS idx_login_logs_email ON login_logs(email);`,
		`CREATE INDEX IF NOT EXISTS idx_login_logs_timestamp ON login_logs(timestamp);`,
		`CREATE TABLE IF NOT EXISTS notifications (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            user_id INTEGER NOT NULL,
            type TEXT NOT NULL,
            title TEXT NOT NULL,
            content TEXT NOT NULL,
            priority TEXT DEFAULT 'normal',
            is_read BOOLEAN DEFAULT 0,
            read_at DATETIME,
            expires_at DATETIME,
            created_at DATETIME DEFAULT (datetime('now')),
            FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE
        );`,
		`CREATE INDEX IF NOT EXISTS idx_notifications_user_id ON notifications(user_id);`,
		`CREATE INDEX IF NOT EXISTS idx_notifications_read ON notifications(is_read);`,
		`CREATE INDEX IF NOT EXISTS idx_notifications_created_at ON notifications(created_at DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_notifications_user_read ON notifications(user_id, is_read);`,
		`CREATE INDEX IF NOT EXISTS idx_devices_user_id ON devices(user_id);`,
		`CREATE INDEX IF NOT EXISTS idx_devices_device_id ON devices(device_id);`,
		`CREATE INDEX IF NOT EXISTS idx_deleted_tasks_user ON deleted_tasks(user_id, is_restorable);`,
		// T1 内网直连：管理员在 Headscale 线下创建的一次性 pre-auth key 池，
		// 配对成功时按设备原子认领下发；服务端不调用 Headscale API
		`CREATE TABLE IF NOT EXISTS tailnet_auth_keys (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            key_value TEXT NOT NULL,
            status TEXT NOT NULL DEFAULT 'available',
            claimed_by_device_id TEXT,
            claimed_at DATETIME,
            created_at DATETIME DEFAULT (datetime('now'))
        );`,
		`CREATE INDEX IF NOT EXISTS idx_tailnet_keys_status ON tailnet_auth_keys(status);`,
	}

	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer rollbackOnExit(tx)
	for _, s := range stmts {
		if _, err := tx.Exec(s); err != nil {
			return err
		}
	}
	// 存量库列迁移：新库建表语句已包含这些列，旧库缺列时才 ALTER。
	// 用 PRAGMA table_info 判存，不依赖驱动错误信息的字符串匹配（"duplicate column"）
	columns := []struct{ table, column, alter string }{
		{"users", "token_valid_before", "ALTER TABLE users ADD COLUMN token_valid_before DATETIME"},
		{"conflicts", "user_id", "ALTER TABLE conflicts ADD COLUMN user_id INTEGER"},
		{"devices", "pairing_expires_at", "ALTER TABLE devices ADD COLUMN pairing_expires_at DATETIME"},
		{"devices", "encryption_key", "ALTER TABLE devices ADD COLUMN encryption_key TEXT"},
		{"tasks", "sort_order", "ALTER TABLE tasks ADD COLUMN sort_order REAL DEFAULT 0"},
		{"tasks", "recurrence_type", "ALTER TABLE tasks ADD COLUMN recurrence_type TEXT DEFAULT ''"},
		{"tasks", "recurrence_series_id", "ALTER TABLE tasks ADD COLUMN recurrence_series_id TEXT DEFAULT ''"},
		{"tasks", "change_seq", "ALTER TABLE tasks ADD COLUMN change_seq INTEGER NOT NULL DEFAULT 0"},
		{"sync_meta", "last_change_seq", "ALTER TABLE sync_meta ADD COLUMN last_change_seq INTEGER NOT NULL DEFAULT 0"},
	}
	for _, c := range columns {
		if err := ensureColumn(tx, c.table, c.column, c.alter); err != nil {
			return err
		}
	}
	if err := migrateChangeSequences(tx); err != nil {
		return fmt.Errorf("迁移同步序列: %w", err)
	}
	if err := migrateV2(tx); err != nil {
		return fmt.Errorf("迁移 v2: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交数据库结构迁移: %w", err)
	}
	// 初始化任务全文索引（FTS5 不可用时自动退回 LIKE）
	InitFTS()
	// Seed default data if empty
	return seedIfEmpty()
}

// migrateChangeSequences repairs old rows without invalidating cursors already
// issued to clients. The backfill and its watermarks become visible together.
func migrateChangeSequences(tx *sql.Tx) error {
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS idx_tasks_user_change_seq ON tasks(user_id, change_seq)`,
		`CREATE INDEX IF NOT EXISTS idx_conflicts_user_id ON conflicts(user_id)`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	// v1 is the first numbered schema migration. Include existing history and
	// its highest issued cursor when assigning sequences to unnumbered tasks.
	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version >= 1 {
		return err
	}
	if err := reconcileChangeWatermarks(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		WITH backfill AS MATERIALIZED (
			SELECT tasks.id, sync_meta.last_change_seq + ROW_NUMBER() OVER (
				PARTITION BY tasks.user_id ORDER BY tasks.id
			) AS seq
			FROM tasks JOIN sync_meta ON sync_meta.user_id = tasks.user_id
			WHERE tasks.change_seq = 0
		)
		UPDATE tasks SET change_seq = backfill.seq FROM backfill WHERE tasks.id = backfill.id
	`); err != nil {
		return err
	}
	if err := reconcileChangeWatermarks(tx); err != nil {
		return err
	}
	_, err := tx.Exec("PRAGMA user_version = 1")
	return err
}

func reconcileChangeWatermarks(tx *sql.Tx) error {
	// 仅统计仍存在用户的任务：历史孤儿任务（user_id 已无对应用户）在 v2 清理，
	// 外键开启后为孤儿 user_id 写 sync_meta 会 FOREIGN KEY 失败
	_, err := tx.Exec(`
		INSERT INTO sync_meta (user_id, last_change_seq)
		SELECT user_id, MAX(change_seq) FROM tasks
		WHERE user_id IS NOT NULL AND user_id IN (SELECT id FROM users)
		GROUP BY user_id
		ON CONFLICT(user_id) DO UPDATE SET last_change_seq = MAX(sync_meta.last_change_seq, excluded.last_change_seq)
	`)
	return err
}

// columnExists 通过 PRAGMA table_info 判断列是否存在（table 仅取内部常量，不接受外部输入）
func columnExists(tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// ensureColumn 仅在列不存在时执行 ALTER TABLE ADD COLUMN，替代对
// "duplicate column" 报错文案做字符串匹配的容错方式
func ensureColumn(tx *sql.Tx, table, column, alterSQL string) error {
	exists, err := columnExists(tx, table, column)
	if err != nil {
		return fmt.Errorf("检查列 %s.%s 失败: %w", table, column, err)
	}
	if exists {
		return nil
	}
	if _, err := tx.Exec(alterSQL); err != nil {
		return fmt.Errorf("迁移 %s.%s 失败: %w", table, column, err)
	}
	return nil
}

// migrateV2 一次性数据修复与清理（v2，由 PRAGMA user_version 门控，只执行一次）：
//  1. tasks.is_deleted 为 NULL 的历史行回填 0（NULL 行对 is_deleted=0 查询不可见；
//     此前每次启动都全表 UPDATE，改为一次即可）
//  2. 重建 login_logs 移除指向 users(email) 的外键：审计表不应依赖用户存在
//     （否则未知邮箱的失败登录无法留痕、修改邮箱因外键冲突失败）
//  3. 清理历史遗留孤儿行：DSN 已开启 _foreign_keys=on，防存量违约数据干扰后续删除/写入
//  4. 修复历史重复 change_seq（批量操作曾共享同一序列，分页拉取跨页边界会漏拉）
//  5. 从 system_config 移除 3 个运行期从不生效的种子键（token 时长只读环境变量、
//     allow_public_registration 无对应注册开关），消除管理面板"配置假象"
func migrateV2(tx *sql.Tx) error {
	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version >= 2 {
		return nil
	}
	for _, stmt := range []string{
		"UPDATE tasks SET is_deleted = 0 WHERE is_deleted IS NULL",
		// SQLite 不支持 DROP FOREIGN KEY，按官方推荐流程重建表
		"CREATE TABLE login_logs_new (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT, ip_address TEXT, success BOOLEAN, timestamp DATETIME)",
		"INSERT INTO login_logs_new (id, email, ip_address, success, timestamp) SELECT id, email, ip_address, success, timestamp FROM login_logs",
		"DROP TABLE login_logs",
		"ALTER TABLE login_logs_new RENAME TO login_logs",
		"CREATE INDEX IF NOT EXISTS idx_login_logs_email ON login_logs(email)",
		"CREATE INDEX IF NOT EXISTS idx_login_logs_timestamp ON login_logs(timestamp)",
		// 孤儿行清理：子表存在但父表用户已不存在的行（users.id 为 PK 不会为 NULL，
		// 用 NOT IN 安全；login_logs 的 email 可空，改用 NOT EXISTS 避免三值逻辑）
		"DELETE FROM tasks WHERE user_id IS NOT NULL AND user_id NOT IN (SELECT id FROM users)",
		"DELETE FROM tokens WHERE user_id IS NOT NULL AND user_id NOT IN (SELECT id FROM users)",
		"DELETE FROM notifications WHERE user_id NOT IN (SELECT id FROM users)",
		"DELETE FROM devices WHERE user_id IS NOT NULL AND user_id NOT IN (SELECT id FROM users)",
		"DELETE FROM deleted_tasks WHERE user_id IS NOT NULL AND user_id NOT IN (SELECT id FROM users)",
		"DELETE FROM sync_meta WHERE user_id NOT IN (SELECT id FROM users)",
		"DELETE FROM conflicts WHERE user_id IS NOT NULL AND user_id NOT IN (SELECT id FROM users)",
		"DELETE FROM admin_logs WHERE admin_id IS NOT NULL AND admin_id NOT IN (SELECT id FROM users)",
		"DELETE FROM login_logs WHERE email IS NOT NULL AND NOT EXISTS (SELECT 1 FROM users WHERE users.email = login_logs.email)",
		"DELETE FROM system_config WHERE key IN ('access_token_duration_minutes','refresh_token_duration_days','allow_public_registration')",
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	if err := dedupeChangeSeqs(tx); err != nil {
		return err
	}
	_, err := tx.Exec("PRAGMA user_version = 2")
	return err
}

// dedupeChangeSeqs 为历史重复 change_seq 的除首行外任务重新分配独立序列。
// 保留每组首行（最小 id）原序列，其余行分配水位之后的新序列（客户端下次同步
// 幂等重拉，不丢数据），确保"change_seq > cursor"分页不会跳过同序列其余行。
func dedupeChangeSeqs(tx *sql.Tx) error {
	rows, err := tx.Query(`
		SELECT id, user_id, change_seq FROM tasks
		WHERE user_id IS NOT NULL AND EXISTS (
			SELECT 1 FROM tasks t2
			WHERE t2.user_id = tasks.user_id AND t2.change_seq = tasks.change_seq AND t2.id != tasks.id
		)
		ORDER BY user_id, change_seq, id
	`)
	if err != nil {
		return err
	}
	type dupRow struct {
		id     int64
		userID int
		seq    int64
	}
	var dups []dupRow
	for rows.Next() {
		var r dupRow
		if err := rows.Scan(&r.id, &r.userID, &r.seq); err != nil {
			_ = rows.Close()
			return err
		}
		dups = append(dups, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	kept := map[string]bool{}
	for _, r := range dups {
		key := fmt.Sprintf("%d:%d", r.userID, r.seq)
		if !kept[key] {
			kept[key] = true
			continue
		}
		newSeq, err := AllocChangeSeq(tx, r.userID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE tasks SET change_seq = ? WHERE id = ?", newSeq, r.id); err != nil {
			return err
		}
	}
	return nil
}

// CloseDB 关闭数据库连接（优雅停机时调用）
func CloseDB() error {
	if DB != nil {
		return DB.Close()
	}
	return nil
}

// seedIfEmpty initializes the first administrator and defaults atomically.
func seedIfEmpty() error {
	var count int
	if err := DB.QueryRow("SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		return fmt.Errorf("检查初始管理员: %w", err)
	}
	if count != 0 {
		return nil
	}
	adminEmail := os.Getenv("INITIAL_ADMIN_EMAIL")
	adminPassword := os.Getenv("INITIAL_ADMIN_PASSWORD")
	production := os.Getenv("ENVIRONMENT") == "production"
	if !production && (adminEmail == "" || adminPassword == "") {
		return nil
	}
	if production && (!validator.IsValidEmail(adminEmail) || len(adminPassword) < 16 ||
		validator.ValidatePassword(adminPassword) != nil || adminPassword == "YourSecurePassword123!") {
		return errors.New("生产首启需要有效的 INITIAL_ADMIN_EMAIL 和非示例的强 INITIAL_ADMIN_PASSWORD（至少 16 字节）")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(adminPassword), 12)
	if err != nil {
		return fmt.Errorf("生成初始管理员密码哈希: %w", err)
	}
	now := time.Now().UTC()
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer rollbackOnExit(tx)
	res, err := tx.Exec("INSERT INTO users (email, password_hash, role, created_at, updated_at) VALUES (?, ?, 'admin', ?, ?)", adminEmail, string(hash), now, now)
	if err != nil {
		return fmt.Errorf("创建初始管理员: %w", err)
	}
	if !production {
		userID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		seq, err := AllocChangeSeq(tx, int(userID))
		if err != nil {
			return err
		}
		// is_deleted 显式写 0：老库该列可能无 DEFAULT 0，依赖默认值会产生 NULL 行
		if _, err := tx.Exec("INSERT INTO tasks (user_id, local_id, server_version, title, status, is_deleted, created_at, updated_at, last_modified, change_seq) VALUES (?, 'sample-1', 0, 'Sample Task', 'todo', 0, ?, ?, ?, ?)", userID, now, now, now, seq); err != nil {
			return err
		}
	}
	if err := initSystemConfig(tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

func initSystemConfig(tx *sql.Tx, now time.Time) error {
	// 仅种子运行期实际生效的三个登录防护键（runtime_config.Apply 热更新 + 启动读回）；
	// token 时长只读环境变量、公开注册无实现，不再落库制造"可配置假象"
	configs := []struct {
		key, value, description string
	}{
		{"max_login_attempts", "5", "Maximum failed login attempts before lockout"},
		{"login_attempt_window_minutes", "15", "Time window in minutes for login attempt counting"},
		{"lockout_duration_minutes", "30", "Account lockout duration in minutes"},
	}
	for _, cfg := range configs {
		if _, err := tx.Exec("INSERT OR IGNORE INTO system_config (key, value, description, updated_at) VALUES (?, ?, ?, ?)",
			cfg.key, cfg.value, cfg.description, now); err != nil {
			return err
		}
	}
	return nil
}

// SaveRefreshToken persists a refresh token for a user for rotation support.
// 令牌以 SHA-256 摘要落库，数据库中不保存明文刷新令牌。
func SaveRefreshToken(userID string, token string, expiresAt time.Time) error {
	_, err := DB.Exec("INSERT INTO tokens (user_id, access_token, refresh_token, expires_at, revoked) VALUES (?, NULL, ?, ?, 0)", userID, hashToken(token), expiresAt.UTC())
	return err
}

// ValidateRefreshToken checks if the given refresh token is valid for the user
func ValidateRefreshToken(userID string, token string) (bool, error) {
	var expiresAt time.Time
	var revoked bool
	err := DB.QueryRow("SELECT expires_at, revoked FROM tokens WHERE user_id = ? AND refresh_token = ?", userID, hashToken(token)).Scan(&expiresAt, &revoked)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
	}
	if revoked {
		return false, nil
	}
	if expiresAt.Before(time.Now()) {
		return false, nil
	}
	return true, nil
}

// RevokeRefreshToken marks a refresh token as revoked (rotation/logout)
func RevokeRefreshToken(userID string, token string) error {
	_, err := DB.Exec("UPDATE tokens SET revoked = 1 WHERE user_id = ? AND refresh_token = ?", userID, hashToken(token))
	return err
}

// ConsumeRefreshToken 原子校验并撤销刷新令牌（一次性认领）。
// 只有未撤销且未过期的令牌会被置为 revoked=1 并返回 true；
// 并发重放同一令牌时仅有一个请求能认领成功。
func ConsumeRefreshToken(userID string, token string) (bool, error) {
	result, err := DB.Exec(
		"UPDATE tokens SET revoked = 1 WHERE user_id = ? AND refresh_token = ? AND revoked = 0 AND expires_at > ?",
		userID, hashToken(token), time.Now().UTC(),
	)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return rows == 1, nil
}

// AllocChangeSeq 在事务内为该用户分配下一个变更序列号（per-user 单调递增），
// 作为同步增量拉取的游标：所有任务写点都在同一事务内分配并写入行的 change_seq。
// 序列号只增不减；冲突分支留下的个别空洞无害——客户端游标是"已见最大序列"，
// 空洞只是跳过缺失编号，不会漏变更。
func AllocChangeSeq(q DBTX, userID int) (int64, error) {
	// 新行 last_change_seq=1；已存在则 +1（ON CONFLICT 仅覆盖冲突路径）
	_, err := q.Exec(
		`INSERT INTO sync_meta (user_id, last_change_seq) VALUES (?, 1)
		 ON CONFLICT(user_id) DO UPDATE SET last_change_seq = last_change_seq + 1`,
		userID)
	if err != nil {
		return 0, err
	}
	var seq int64
	err = q.QueryRow("SELECT last_change_seq FROM sync_meta WHERE user_id = ?", userID).Scan(&seq)
	return seq, err
}

// GetMaxChangeSeq 返回该用户已分配的最大变更序列号（同步响应的 last_cursor 水位）。
// q 传同步事务可在提交前读到本请求分配的水位（提交后独立读会与并发提交产生 TOCTOU 跳变）。
func GetMaxChangeSeq(q DBTX, userID int) (int64, error) {
	var seq int64
	err := q.QueryRow("SELECT COALESCE(MAX(last_change_seq), 0) FROM sync_meta WHERE user_id = ?", userID).Scan(&seq)
	return seq, err
}

// SyncFetchPageLimit 单次同步拉取的行数上限：积压大量变更（新设备首同步、
// 长期离线设备）时一次性全量拉取会长时间持有 SQLite 写锁，且响应体（含加密
// 路径的内存缓冲）无界膨胀。改为分批拉取，每批后游标推进到批头，余量续拉。
const SyncFetchPageLimit = 1000

// GetTasksChangedSinceSeq 返回 change_seq 大于指定游标的任务（含软删除），用于增量同步拉取。
// 序列号单调且与写入事务同提交：无时钟精度边界，同秒并发变更逐一可见，
// 客户端按 server_id 幂等回放即可，无需时间戳比较。
// q 传同步事务可在提交前读到本请求自身写入（供 echo 去重），避免提交后独立读的竞态。
// 返回值：本批任务、本批最大 change_seq、是否可能还有未拉取的后续批次
// （批次拉满 SyncFetchPageLimit 行即 hasMore，下一轮以 batchMaxSeq 为游标续拉）。
func GetTasksChangedSinceSeq(q DBTX, userID int, sinceSeq int64) ([]map[string]interface{}, int64, bool, error) {
	// 注意：必须携带 due_at/created_at/completed_at，否则对端（安卓增量拉取）会丢失
	// 截止时间与完成时间——服务端生成的循环任务下一次 occurrence 也会因此缺 due_at
	rows, err := q.Query(`
		SELECT id, COALESCE(local_id,''), server_version, title, COALESCE(description,''),
		       status, COALESCE(priority,'medium'), is_deleted, updated_at, last_modified,
		       COALESCE(due_at,''), COALESCE(created_at,''), COALESCE(completed_at,''),
		       COALESCE(sort_order,0), COALESCE(recurrence_type,''), COALESCE(recurrence_series_id,''),
		       change_seq
		FROM tasks
		WHERE user_id = ? AND change_seq > ?
		ORDER BY change_seq ASC
		LIMIT ?
	`, userID, sinceSeq, SyncFetchPageLimit)
	if err != nil {
		return nil, 0, false, err
	}
	defer func() { _ = rows.Close() }()

	var results []map[string]interface{}
	var batchMaxSeq int64
	for rows.Next() {
		var id int64
		var localID, title, description, status, priority string
		var serverVersion int
		var isDeleted bool
		var updatedAt, lastModified sql.NullTime
		var dueAt, createdAt, completedAt string
		var sortOrder float64
		var recurrenceType, recurrenceSeriesID string
		var changeSeq int64
		if err := rows.Scan(&id, &localID, &serverVersion, &title, &description, &status, &priority,
			&isDeleted, &updatedAt, &lastModified, &dueAt, &createdAt, &completedAt,
			&sortOrder, &recurrenceType, &recurrenceSeriesID, &changeSeq); err != nil {
			return nil, 0, false, err
		}
		// ORDER BY change_seq ASC：逐行覆盖后 batchMaxSeq 即本批最大序列
		batchMaxSeq = changeSeq
		results = append(results, map[string]interface{}{
			"id":                   id,
			"local_id":             localID,
			"server_version":       serverVersion,
			"title":                title,
			"description":          description,
			"status":               status,
			"priority":             priority,
			"is_deleted":           isDeleted,
			"updated_at":           nullTimeRFC3339(updatedAt),
			"last_modified":        nullTimeRFC3339(lastModified),
			"due_at":               dueAt,
			"created_at":           createdAt,
			"completed_at":         completedAt,
			"sort_order":           sortOrder,
			"recurrence_type":      recurrenceType,
			"recurrence_series_id": recurrenceSeriesID,
			"op":                   "update",
		})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	return results, batchMaxSeq, len(results) == SyncFetchPageLimit, nil
}

// nullTimeRFC3339 将可空时间列格式化为 RFC3339，NULL 返回空串
func nullTimeRFC3339(t sql.NullTime) string {
	if !t.Valid {
		return ""
	}
	return t.Time.UTC().Format(time.RFC3339)
}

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

// GetTasksStreaming 流式获取任务（用于大规模导出）
func GetTasksStreaming(userID int, batchSize int, processFunc func([]map[string]interface{}) error) error {
	offset := 0

	for {
		query := `
			SELECT id, local_id, server_version, title, description, status, priority,
			       due_at, created_at, updated_at, completed_at, is_deleted, last_modified,
			       sort_order, recurrence_type, recurrence_series_id
			FROM tasks
			WHERE user_id = ? AND is_deleted = 0
			ORDER BY created_at DESC
			LIMIT ? OFFSET ?
		`
		rows, err := DB.Query(query, userID, batchSize, offset)
		if err != nil {
			return err
		}

		var batch []map[string]interface{}
		for rows.Next() {
			var id int64
			var localID sql.NullString
			var serverVersion sql.NullInt64
			var title sql.NullString
			var description sql.NullString
			var status sql.NullString
			var priority sql.NullString
			var dueAt sql.NullString
			var createdAt sql.NullString
			var updatedAt sql.NullString
			var completedAt sql.NullString
			var isDeleted sql.NullBool
			var lastModified sql.NullString
			var sortOrderVal sql.NullFloat64
			var recurrenceType, recurrenceSeriesID sql.NullString
			if err := rows.Scan(&id, &localID, &serverVersion, &title, &description, &status, &priority, &dueAt, &createdAt, &updatedAt, &completedAt, &isDeleted, &lastModified,
				&sortOrderVal, &recurrenceType, &recurrenceSeriesID); err != nil {
				_ = rows.Close()
				return err
			}
			row := map[string]interface{}{
				"id":       id,
				"local_id": localID.String,
				"server_version": func() interface{} {
					if serverVersion.Valid {
						return serverVersion.Int64
					}
					return 0
				}(),
				"title":         title.String,
				"description":   description.String,
				"status":        status.String,
				"priority":      priority.String,
				"due_at":        dueAt.String,
				"created_at":    createdAt.String,
				"updated_at":    updatedAt.String,
				"completed_at":  completedAt.String,
				"is_deleted":    isDeleted.Bool,
				"last_modified": lastModified.String,
				"sort_order": func() interface{} {
					if sortOrderVal.Valid {
						return sortOrderVal.Float64
					}
					return 0
				}(),
				"recurrence_type":      recurrenceType.String,
				"recurrence_series_id": recurrenceSeriesID.String,
			}
			batch = append(batch, row)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()

		if len(batch) == 0 {
			break
		}

		if err := processFunc(batch); err != nil {
			return err
		}

		offset += batchSize
	}

	return nil
}

// escapeLikePattern 转义 LIKE 通配符，配合 ESCAPE '\' 使用，防止搜索词里的 %/_ 匹配全表
func escapeLikePattern(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "%", "\\%")
	s = strings.ReplaceAll(s, "_", "\\_")
	return s
}

func GetTasksFiltered(userID int, page, pageSize int, status, priority, search, sortBy, sortOrder string) ([]map[string]interface{}, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}
	offset := (page - 1) * pageSize

	whereClause := "WHERE user_id = ? AND is_deleted = 0"
	args := []interface{}{userID}

	if status != "" {
		whereClause += " AND status = ?"
		args = append(args, status)
	}
	if priority != "" {
		whereClause += " AND priority = ?"
		args = append(args, priority)
	}
	if search != "" {
		// 优先走全文索引（构建时启用 sqlite_fts5）；不可用或查询过短时退回 LIKE。
		// LIKE 回退路径需转义 % 和 _：否则用户搜索"%_"会被当作通配符，返回全表
		if ftsAvailable {
			if match := buildFTSQuery(search); match != "" {
				whereClause += " AND id IN (SELECT rowid FROM tasks_fts WHERE tasks_fts MATCH ?)"
				args = append(args, match)
			} else {
				whereClause += " AND (title LIKE ? ESCAPE '\\' OR description LIKE ? ESCAPE '\\')"
				searchPattern := "%" + escapeLikePattern(search) + "%"
				args = append(args, searchPattern, searchPattern)
			}
		} else {
			whereClause += " AND (title LIKE ? ESCAPE '\\' OR description LIKE ? ESCAPE '\\')"
			searchPattern := "%" + escapeLikePattern(search) + "%"
			args = append(args, searchPattern, searchPattern)
		}
	}

	var total int
	countQuery := "SELECT COUNT(*) FROM tasks " + whereClause
	err := DB.QueryRow(countQuery, args...).Scan(&total)
	if err != nil {
		return nil, 0, err
	}

	// manual 排序按用户拖拽顺序（sort_order 升序），同序值回退创建时间倒序，保证老数据（sort_order 全 0）平滑过渡
	var orderBy string
	if sortBy == "manual" {
		orderBy = "sort_order ASC, created_at DESC"
	} else {
		sortField := "created_at"
		switch sortBy {
		case "updated_at":
			sortField = "updated_at"
		case "priority":
			sortField = "CASE priority WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END"
		}

		order := "DESC"
		if sortOrder == "asc" {
			order = "ASC"
		}
		orderBy = fmt.Sprintf("%s %s", sortField, order)
	}

	query := fmt.Sprintf(`
		SELECT id, local_id, server_version, title, description, status, priority,
			due_at, created_at, updated_at, completed_at, is_deleted, last_modified,
			sort_order, recurrence_type, recurrence_series_id
		FROM tasks
		%s
		ORDER BY %s
		LIMIT ? OFFSET ?
	`, whereClause, orderBy)

	args = append(args, pageSize, offset)
	rows, err := DB.Query(query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	var results []map[string]interface{}
	for rows.Next() {
		var id int64
		var localID sql.NullString
		var serverVersion sql.NullInt64
		var title, description, statusVal, priorityVal sql.NullString
		var dueAt, createdAt, updatedAt, completedAt sql.NullString
		var isDeleted sql.NullBool
		var lastModified sql.NullString
		var sortOrderVal sql.NullFloat64
		var recurrenceType, recurrenceSeriesID sql.NullString

		if err := rows.Scan(&id, &localID, &serverVersion, &title, &description, &statusVal, &priorityVal,
			&dueAt, &createdAt, &updatedAt, &completedAt, &isDeleted, &lastModified,
			&sortOrderVal, &recurrenceType, &recurrenceSeriesID); err != nil {
			return nil, 0, err
		}

		row := map[string]interface{}{
			"id":       id,
			"local_id": localID.String,
			"server_version": func() interface{} {
				if serverVersion.Valid {
					return serverVersion.Int64
				}
				return nil
			}(),
			"title":         title.String,
			"description":   description.String,
			"status":        statusVal.String,
			"priority":      priorityVal.String,
			"due_at":        dueAt.String,
			"created_at":    createdAt.String,
			"updated_at":    updatedAt.String,
			"completed_at":  completedAt.String,
			"is_deleted":    isDeleted.Bool,
			"last_modified": lastModified.String,
			"sort_order": func() interface{} {
				if sortOrderVal.Valid {
					return sortOrderVal.Float64
				}
				return 0
			}(),
			"recurrence_type":      recurrenceType.String,
			"recurrence_series_id": recurrenceSeriesID.String,
		}
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return results, total, nil
}

// GetTaskByID 根据ID获取单个任务
func GetTaskByID(taskID int64, userID int) (map[string]interface{}, error) {
	var id int64
	var localID sql.NullString
	var serverVersion sql.NullInt64
	var title, description, status, priority sql.NullString
	var dueAt, createdAt, updatedAt, completedAt sql.NullString
	var isDeleted sql.NullBool
	var lastModified sql.NullString
	var sortOrderVal sql.NullFloat64
	var recurrenceType, recurrenceSeriesID sql.NullString

	err := DB.QueryRow(`
		SELECT id, local_id, server_version, title, description, status, priority, 
		       due_at, created_at, updated_at, completed_at, is_deleted, last_modified,
		       sort_order, recurrence_type, recurrence_series_id
		FROM tasks 
		WHERE id = ? AND user_id = ?
	`, taskID, userID).Scan(&id, &localID, &serverVersion, &title, &description,
		&status, &priority, &dueAt, &createdAt, &updatedAt, &completedAt, &isDeleted, &lastModified,
		&sortOrderVal, &recurrenceType, &recurrenceSeriesID)

	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("任务不存在")
		}
		return nil, err
	}

	return map[string]interface{}{
		"id":       id,
		"local_id": localID.String,
		"server_version": func() interface{} {
			if serverVersion.Valid {
				return serverVersion.Int64
			}
			return nil
		}(),
		"title":         title.String,
		"description":   description.String,
		"status":        status.String,
		"priority":      priority.String,
		"due_at":        dueAt.String,
		"created_at":    createdAt.String,
		"updated_at":    updatedAt.String,
		"completed_at":  completedAt.String,
		"is_deleted":    isDeleted.Bool,
		"last_modified": lastModified.String,
		"sort_order": func() interface{} {
			if sortOrderVal.Valid {
				return sortOrderVal.Float64
			}
			return 0
		}(),
		"recurrence_type":      recurrenceType.String,
		"recurrence_series_id": recurrenceSeriesID.String,
	}, nil
}

// CreateTask 创建新任务
func CreateTask(userID int, localID, title string) (int64, error) {
	now := time.Now().UTC()
	tx, err := DB.Begin()
	if err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	seq, err := AllocChangeSeq(tx, userID)
	if err != nil {
		return 0, err
	}
	result, err := tx.Exec(`
		INSERT INTO tasks (user_id, local_id, server_version, title, status, is_deleted, created_at, updated_at, last_modified, change_seq)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?, ?)
	`, userID, localID, 1, title, "todo", now, now, now, seq)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	committed = true
	return result.LastInsertId()
}

// CreateTaskFull 创建带完整字段的新任务（REST 创建路径使用）
// status/priority 为空时补默认值，dueAt 为空时写入 NULL
func CreateTaskFull(userID int, localID, title, description, status, priority, dueAt string) (int64, error) {
	if status == "" {
		status = "todo"
	}
	if priority == "" {
		priority = "medium"
	}
	now := time.Now().UTC()
	var due interface{}
	if dueAt != "" {
		due = dueAt
	}
	// 完成时间服务端推导：创建即 done 的任务直接记完成时间（创建前无旧状态，视为非 done → done）。
	// 以 RFC3339 字符串存储，与 delta/REST 同步路径一致，避免 time.Time 绑定成 space 格式造成双轨
	var completedAt interface{}
	if status == "done" {
		completedAt = now.Format(time.RFC3339)
	}
	tx, err := DB.Begin()
	if err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	seq, err := AllocChangeSeq(tx, userID)
	if err != nil {
		return 0, err
	}
	result, err := tx.Exec(`
		INSERT INTO tasks (user_id, local_id, server_version, title, description, status, priority, due_at, is_deleted, created_at, updated_at, last_modified, completed_at, change_seq)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?)
	`, userID, localID, 1, title, description, status, priority, due, now, now, now, completedAt, seq)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	committed = true
	return result.LastInsertId()
}

// dueAt/hasDueAt：hasDueAt 为 true 时更新 due_at（空串表示清除），否则保持原值
// extra 非 nil 时按指针是否为 nil 决定是否更新手动排序/循环任务字段
func UpdateTaskFull(taskID int64, userID int, title, description, status, priority string, dueAt string, hasDueAt bool, extra *TaskExtraFields) error {
	now := time.Now().UTC()

	query := "UPDATE tasks SET "
	var args []interface{}

	if title != "" {
		query += "title = ?, "
		args = append(args, title)
	}
	if description != "" {
		query += "description = ?, "
		args = append(args, description)
	}
	if status != "" {
		query += "status = ?, "
		args = append(args, status)
	}
	if priority != "" {
		query += "priority = ?, "
		args = append(args, priority)
	}
	if hasDueAt {
		query += "due_at = ?, "
		if dueAt == "" {
			args = append(args, nil)
		} else {
			args = append(args, dueAt)
		}
	}
	if extra != nil {
		if extra.SortOrder != nil {
			query += "sort_order = ?, "
			args = append(args, *extra.SortOrder)
		}
		if extra.RecurrenceType != nil {
			query += "recurrence_type = ?, "
			args = append(args, *extra.RecurrenceType)
		}
		if extra.RecurrenceSeriesID != nil {
			query += "recurrence_series_id = ?, "
			args = append(args, *extra.RecurrenceSeriesID)
		}
	}

	// REST 写路径必须递增 server_version：其他设备 delta sync 依赖版本号做冲突判定，
	// 不变递则会命中"CV==oldVer 正常更新"分支静默覆盖，且服务端不记冲突。
	// WHERE 子句在事务内拼接完成时间片段之后追加，保证占位符与参数顺序一致
	query += "server_version = server_version + 1, updated_at = ?, last_modified = ?, change_seq = ?"

	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	// 序列分配（写操作取锁）与更新同事务：失败回滚时分配一并撤销，游标水位不留空洞
	seq, err := AllocChangeSeq(tx, userID)
	if err != nil {
		return err
	}
	args = append(args, now, now, seq)
	// 完成时间服务端推导（唯一事实源）：仅当本次显式更新 status 时按迁移推导，
	// 客户端携带的 completed_at 一律忽略；状态未变保持原值。
	// 旧状态在取锁后的事务内读取，与本次 UPDATE 一致，避免推导基准被并发写打陈旧
	if status != "" {
		var oldTaskStatus string
		_ = tx.QueryRow("SELECT status FROM tasks WHERE id = ? AND user_id = ?", taskID, userID).Scan(&oldTaskStatus)
		if derived := DeriveCompletedAt(oldTaskStatus, status, true, now); derived != nil {
			query += ", completed_at = ?"
			if *derived == "" {
				args = append(args, nil)
			} else {
				args = append(args, *derived)
			}
		}
	}
	query += " WHERE id = ? AND user_id = ?"
	args = append(args, taskID, userID)

	result, err := tx.Exec(query, args...)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return fmt.Errorf("任务不存在")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

// DeleteTask 删除任务（软删除），并写入回收站记录以支持撤销恢复（与批量删除行为一致）
func DeleteTask(taskID int64, userID int) error {
	now := time.Now().UTC()
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		} else {
			_ = tx.Commit()
		}
	}()

	// 软删同步递增 server_version，保证跨设备 sync 的版本冲突判定不断裂
	seq, err := AllocChangeSeq(tx, userID)
	if err != nil {
		return err
	}
	result, err := tx.Exec(`
		UPDATE tasks
		SET is_deleted = 1, server_version = server_version + 1, updated_at = ?, last_modified = ?, change_seq = ?
		WHERE id = ? AND user_id = ? AND is_deleted = 0
	`, now, now, seq, taskID, userID)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		err = fmt.Errorf("任务不存在")
		return err
	}

	// 写入回收站记录，供 30 秒内撤销恢复使用
	var localID, title, description, status, priority, dueAt, createdAt string
	var serverVersion int
	err = tx.QueryRow(
		"SELECT COALESCE(local_id,''), server_version, title, COALESCE(description,''), status, COALESCE(priority,'medium'), COALESCE(due_at,''), COALESCE(created_at,'') FROM tasks WHERE id = ?",
		taskID,
	).Scan(&localID, &serverVersion, &title, &description, &status, &priority, &dueAt, &createdAt)
	if err != nil {
		return err
	}

	taskMap := map[string]interface{}{
		"id":             taskID,
		"local_id":       localID,
		"server_version": serverVersion,
		"title":          title,
		"description":    description,
		"status":         status,
		"priority":       priority,
		"due_at":         dueAt,
		"created_at":     createdAt,
	}
	taskJSON, err := json.Marshal(taskMap)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(
		"INSERT INTO deleted_tasks (task_id, user_id, task_data, deleted_at) VALUES (?, ?, ?, ?)",
		taskID, userID, string(taskJSON), now,
	); err != nil {
		return err
	}
	return err
}

// CleanupExpiredTokens 清理过期的令牌
func CleanupExpiredTokens() error {
	if _, err := DB.Exec("DELETE FROM tokens WHERE expires_at < ?", time.Now().UTC()); err != nil {
		return err
	}
	// 同步清理已过期的黑名单记录
	return cleanupExpiredBlacklistedTokens()
}

// CleanupOldLoginLogs 清理旧的登录日志（保留 30 天）
func CleanupOldLoginLogs() error {
	thirtyDaysAgo := time.Now().UTC().AddDate(0, 0, -30)
	_, err := DB.Exec("DELETE FROM login_logs WHERE timestamp < ?", thirtyDaysAgo)
	return err
}

// ============ Admin Management Functions ============

// GetUserRole 获取用户的角色
func GetUserRole(userID string) (string, error) {
	var role string
	err := DB.QueryRow("SELECT role FROM users WHERE id = ?", userID).Scan(&role)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", fmt.Errorf("用户不存在")
		}
		return "", err
	}
	return role, nil
}

// GetAllUsers 获取所有用户列表
func GetAllUsers() ([]map[string]interface{}, error) {
	rows, err := DB.Query(`
		SELECT id, email, role, failed_attempts, locked_until, must_change_password, created_at, updated_at
		FROM users ORDER BY created_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var results []map[string]interface{}
	for rows.Next() {
		var id int64
		var email, role string
		var failedAttempts int
		var lockedUntil sql.NullTime
		var mustChangePassword bool
		var createdAt, updatedAt string

		if err := rows.Scan(&id, &email, &role, &failedAttempts, &lockedUntil, &mustChangePassword, &createdAt, &updatedAt); err != nil {
			return nil, err
		}

		results = append(results, map[string]interface{}{
			"id":              id,
			"email":           email,
			"role":            role,
			"failed_attempts": failedAttempts,
			"locked_until": func() interface{} {
				if lockedUntil.Valid {
					return lockedUntil.Time.Format(time.RFC3339)
				}
				return nil
			}(),
			"must_change_password": mustChangePassword,
			"created_at":           createdAt,
			"updated_at":           updatedAt,
			"is_locked":            lockedUntil.Valid && lockedUntil.Time.After(time.Now()),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// GetUsersPaginated 分页获取用户列表
func GetUsersPaginated(page, pageSize int, email, role string) ([]map[string]interface{}, int, error) {
	// 验证分页参数
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	offset := (page - 1) * pageSize

	// 构建查询条件
	query := "SELECT COUNT(*) FROM users WHERE 1=1"
	args := []interface{}{}

	if email != "" {
		query += " AND email LIKE ?"
		args = append(args, "%"+email+"%")
	}
	if role != "" && (role == "admin" || role == "user") {
		query += " AND role = ?"
		args = append(args, role)
	}

	var total int
	err := DB.QueryRow(query, args...).Scan(&total)
	if err != nil {
		return nil, 0, err
	}

	// 获取分页数据
	query = `
		SELECT id, email, role, failed_attempts, locked_until, must_change_password, created_at, updated_at
		FROM users WHERE 1=1
	`

	if email != "" {
		query += " AND email LIKE ?"
	}
	if role != "" && (role == "admin" || role == "user") {
		query += " AND role = ?"
	}

	query += " ORDER BY created_at DESC LIMIT ? OFFSET ?"
	results := append(args, pageSize, offset)

	rows, err := DB.Query(query, results...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	var userResults []map[string]interface{}
	for rows.Next() {
		var id int64
		var emailStr, userRole string
		var failedAttempts int
		var lockedUntil sql.NullTime
		var mustChangePassword bool
		var createdAt, updatedAt string

		if err := rows.Scan(&id, &emailStr, &userRole, &failedAttempts, &lockedUntil, &mustChangePassword, &createdAt, &updatedAt); err != nil {
			return nil, 0, err
		}

		userResults = append(userResults, map[string]interface{}{
			"id":              id,
			"email":           emailStr,
			"role":            userRole,
			"failed_attempts": failedAttempts,
			"locked_until": func() interface{} {
				if lockedUntil.Valid {
					return lockedUntil.Time.Format(time.RFC3339)
				}
				return nil
			}(),
			"must_change_password": mustChangePassword,
			"created_at":           createdAt,
			"updated_at":           updatedAt,
			"is_locked":            lockedUntil.Valid && lockedUntil.Time.After(time.Now()),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	return userResults, total, nil
}

// CreateUser 创建新用户
func CreateUser(email, password, role string) (int64, error) {
	// 检查邮箱是否已存在
	var count int
	err := DB.QueryRow("SELECT COUNT(*) FROM users WHERE email = ?", email).Scan(&count)
	if err != nil {
		return 0, err
	}
	if count > 0 {
		return 0, fmt.Errorf("邮箱已被注册")
	}

	// 验证角色
	if role != "admin" && role != "user" {
		return 0, fmt.Errorf("无效的角色")
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC()
	result, err := DB.Exec(
		"INSERT INTO users (email, password_hash, role, must_change_password, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
		email, string(hash), role, role == "admin", now, now,
	)
	if err != nil {
		return 0, err
	}

	return result.LastInsertId()
}

// UpdateUser 更新用户信息（同一事务内完成"读旧角色 → 检查 → 写"，避免竞态降级最后一个管理员）
func UpdateUser(userID int64, email, role string) error {
	now := time.Now().UTC()
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		} else {
			_ = tx.Commit()
		}
	}()

	var oldRole string
	if err = tx.QueryRow("SELECT role FROM users WHERE id = ?", userID).Scan(&oldRole); err != nil {
		return err
	}

	// 最后一名管理员禁止降级（与 DeleteUser 的保护对称：删除路径已有 adminCount<=1 检查）
	if role == "user" && oldRole == "admin" {
		var adminCount int
		if err = tx.QueryRow("SELECT COUNT(*) FROM users WHERE role = 'admin'").Scan(&adminCount); err != nil {
			return err
		}
		if adminCount <= 1 {
			return fmt.Errorf("无法降级最后一个管理员")
		}
	}

	if _, err = tx.Exec("UPDATE users SET email = ?, role = ?, updated_at = ? WHERE id = ?", email, role, now, userID); err != nil {
		return err
	}
	return nil
}

// ResetUserPassword 重置用户密码，并撤销该用户全部刷新令牌（旧令牌立即失效）
func ResetUserPassword(userID int64, newPassword string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), 12)
	if err != nil {
		return err
	}

	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer rollbackOnExit(tx)

	// 密码重置后旧刷新令牌全部作废，防止凭据泄露后持续换发访问令牌
	if _, err = tx.Exec("DELETE FROM tokens WHERE user_id = ?", userID); err != nil {
		return err
	}
	// 取得写锁后取时间，避免等待同时进行的轮换时提前记录撤销水位。
	now := time.Now().UTC()
	// 密码重置后旧刷新令牌全部作废；同时记录凭证生效时间点：
	// 此前签发的 access token 即使未过期也立即失效（只看 refresh 表会留下最长 15 分钟窗口）
	if _, err = tx.Exec("UPDATE users SET password_hash = ?, must_change_password = ?, token_valid_before = ?, updated_at = ? WHERE id = ?",
		string(hash), true, now, now, userID); err != nil {
		return err
	}
	return tx.Commit()
}

var (
	// ErrSamePassword 新密码与旧密码相同
	ErrSamePassword = errors.New("新密码必须与旧密码不同")
	// ErrPasswordStateChanged 提交前旧哈希已被并发操作（如管理员重置）改变
	ErrPasswordStateChanged = errors.New("账户状态已变更")
)

// ChangeOwnPassword 自助改密：旧哈希匹配才更新（CAS，防覆盖并发管理员重置），
// 同事务内撤销该用户全部刷新令牌并抬升凭证水位；清掉强制改密标记。
// 返回新哈希，供调用方以哈希匹配校验签发新会话。
// 水位在取得写锁后取值：调用方须在本函数返回（提交）之后再签发新令牌，
// 新令牌 iat 晚于水位，CheckAccess 的 issuedAt >= token_valid_before 才成立。
func ChangeOwnPassword(userID, oldHash, newPassword string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), 12)
	if err != nil {
		return "", err
	}
	if bcrypt.CompareHashAndPassword([]byte(oldHash), []byte(newPassword)) == nil {
		return "", ErrSamePassword
	}

	tx, err := DB.Begin()
	if err != nil {
		return "", err
	}
	defer rollbackOnExit(tx)

	// 与 ResetUserPassword 同构：先写（取得写锁）再取水位时间
	if _, err = tx.Exec("DELETE FROM tokens WHERE user_id = ?", userID); err != nil {
		return "", err
	}
	now := time.Now().UTC()
	res, err := tx.Exec(
		"UPDATE users SET password_hash = ?, must_change_password = 0, token_valid_before = ?, updated_at = ? WHERE id = ? AND password_hash = ?",
		string(hash), now, now, userID, oldHash)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", err
	} else if n != 1 {
		return "", ErrPasswordStateChanged
	}
	return string(hash), tx.Commit()
}

// GetTokenValidBefore 返回用户的凭证最早生效时间；NULL 表示不做时间校验（历史账号）。
// 重置密码后该值为重置时刻，此前签发的 access token 即使签名有效也必须拒绝。
func GetTokenValidBefore(userID string) (*time.Time, error) {
	var validBefore sql.NullTime
	err := DB.QueryRow("SELECT token_valid_before FROM users WHERE id = ?", userID).Scan(&validBefore)
	if err != nil {
		return nil, err
	}
	if !validBefore.Valid {
		return nil, nil
	}
	t := validBefore.Time.UTC()
	return &t, nil
}

// LockUserAccount 锁定用户账户
func LockUserAccount(userID int64, durationMinutes int) error {
	// 锁定时间由 Go 侧计算：SQLite 的 datetime modifier 不支持 %d 字面量，
	// 原实现会把无效 modifier 传入 datetime() 得到 NULL，导致锁定从未生效
	lockedUntil := time.Now().UTC().Add(time.Duration(durationMinutes) * time.Minute)
	_, err := DB.Exec(
		"UPDATE users SET locked_until = ?, updated_at = ? WHERE id = ?",
		lockedUntil, time.Now().UTC(), userID,
	)
	return err
}

// CountAdmins 统计当前有效（未锁定）的管理员数量（用于"最后一名管理员"保护类校验）：
// 已被锁定的管理员剔除在外，否则两名管理员其一被锁定时计数为 2，锁掉另一名后无人能解锁
func CountAdmins() (int, error) {
	var count int
	err := DB.QueryRow("SELECT COUNT(*) FROM users WHERE role = 'admin' AND (locked_until IS NULL OR datetime(locked_until) <= datetime('now'))").Scan(&count)
	if err != nil {
		return 0, err
	}
	return count, nil
}

// UnlockUserAccount 解锁用户账户
func UnlockUserAccount(userID int64) error {
	_, err := DB.Exec("UPDATE users SET locked_until = NULL, failed_attempts = 0, updated_at = ? WHERE id = ?",
		time.Now().UTC(), userID)
	return err
}

// DeleteUser 删除用户（硬删除），并级联清理其名下业务数据；
// admin_logs 中仅清理 admin_id 指向该用户的记录（外键约束），
// 其作为操作目标的审计记录（target_* 无外键）保留
func DeleteUser(userID int64) error {
	// 检查是否为最后一个管理员
	var adminCount int
	err := DB.QueryRow("SELECT COUNT(*) FROM users WHERE role = 'admin'").Scan(&adminCount)
	if err != nil {
		return err
	}

	var isAdmin string
	err = DB.QueryRow("SELECT role FROM users WHERE id = ?", userID).Scan(&isAdmin)
	if err != nil {
		return err
	}

	if isAdmin == "admin" && adminCount <= 1 {
		return fmt.Errorf("无法删除最后一个管理员")
	}

	var email string
	if err := DB.QueryRow("SELECT email FROM users WHERE id = ?", userID).Scan(&email); err != nil {
		return err
	}

	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		} else {
			_ = tx.Commit()
		}
	}()

	stmts := []struct {
		query string
		arg   interface{}
	}{
		{"DELETE FROM sync_meta WHERE user_id = ?", userID},
		{"DELETE FROM conflicts WHERE user_id = ?", userID},
		{"DELETE FROM deleted_tasks WHERE user_id = ?", userID},
		{"DELETE FROM tasks WHERE user_id = ?", userID},
		{"DELETE FROM notifications WHERE user_id = ?", userID},
		{"DELETE FROM devices WHERE user_id = ?", userID},
		{"DELETE FROM tokens WHERE user_id = ?", userID},
		{"DELETE FROM login_logs WHERE email = ?", email},
		// admin_logs 外键指向 users(id)：外键约束生效后，须先清日志再删用户，
		// 否则删除有操作记录的管理员会因 FOREIGN KEY 冲突失败
		{"DELETE FROM admin_logs WHERE admin_id = ?", userID},
		{"DELETE FROM users WHERE id = ?", userID},
	}
	for _, s := range stmts {
		if _, err = tx.Exec(s.query, s.arg); err != nil {
			return err
		}
	}
	return err
}

// LogAdminAction 记录管理员操作
func LogAdminAction(adminID int, adminEmail, action, targetEmail string, targetUserID int64, details, ipAddress string) error {
	_, err := DB.Exec(
		"INSERT INTO admin_logs (admin_id, admin_email, action, target_user_id, target_email, details, ip_address, timestamp) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		adminID, adminEmail, action, targetUserID, targetEmail, details, ipAddress, time.Now().UTC(),
	)
	return err
}

// LogExportAction 记录导出操作审计日志
func LogExportAction(userID int, exportType, format string, count int) error {
	_, err := DB.Exec(
		"INSERT INTO admin_logs (admin_id, admin_email, action, target_user_id, target_email, details, ip_address, timestamp) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		userID, "", "export_"+exportType, 0, "", fmt.Sprintf("格式: %s, 导出条数: %d", format, count), "", time.Now().UTC(),
	)
	return err
}

// GetAdminLogs 获取管理员操作日志
func GetAdminLogs(filters map[string]string) ([]map[string]interface{}, error) {
	// 显式列名：与下方 Scan 列序一一对应，避免给表加列后 SELECT * 改变列序导致 Scan 失败
	query := "SELECT id, admin_id, admin_email, action, target_user_id, target_email, details, ip_address, timestamp FROM admin_logs WHERE 1=1"
	args := []interface{}{}

	if email, ok := filters["email"]; ok && email != "" {
		query += " AND admin_email LIKE ?"
		args = append(args, "%"+email+"%")
	}

	if targetEmail, ok := filters["target_email"]; ok && targetEmail != "" {
		query += " AND target_email LIKE ?"
		args = append(args, "%"+targetEmail+"%")
	}

	if action, ok := filters["action"]; ok && action != "" {
		query += " AND action = ?"
		args = append(args, action)
	}

	if startTime, ok := filters["start_time"]; ok && startTime != "" {
		query += " AND timestamp >= ?"
		args = append(args, startTime)
	}

	if endTime, ok := filters["end_time"]; ok && endTime != "" {
		query += " AND timestamp <= ?"
		args = append(args, endTime)
	}

	query += " ORDER BY timestamp DESC LIMIT ? OFFSET ?"
	pageSize, _ := strconv.Atoi(filters["page_size"])
	page, _ := strconv.Atoi(filters["page"])
	if pageSize <= 0 {
		pageSize = 50
	} else if pageSize > 100 {
		pageSize = 100
	}
	if page <= 0 {
		page = 1
	}
	args = append(args, pageSize, (page-1)*pageSize)

	rows, err := DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var results []map[string]interface{}
	for rows.Next() {
		var id, adminID, targetUserID int
		var adminEmail, action, targetEmail, details, ipAddress, timestamp string
		if err := rows.Scan(&id, &adminID, &adminEmail, &action, &targetUserID, &targetEmail, &details, &ipAddress, &timestamp); err != nil {
			return nil, err
		}
		results = append(results, map[string]interface{}{
			"id":             id,
			"admin_id":       adminID,
			"admin_email":    adminEmail,
			"action":         action,
			"target_user_id": targetUserID,
			"target_email":   targetEmail,
			"details":        details,
			"ip_address":     ipAddress,
			"timestamp":      timestamp,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// GetLoginLogsWithFilters 获取登录日志（带过滤）
func GetLoginLogsWithFilters(filters map[string]string) ([]map[string]interface{}, error) {
	// 显式列名：与下方 Scan 列序一一对应，避免给表加列后 SELECT * 改变列序导致 Scan 失败
	query := "SELECT id, email, ip_address, success, timestamp FROM login_logs WHERE 1=1"
	args := []interface{}{}

	if email, ok := filters["email"]; ok && email != "" {
		query += " AND email LIKE ?"
		args = append(args, "%"+email+"%")
	}

	if success, ok := filters["success"]; ok && success != "" {
		query += " AND success = ?"
		args = append(args, success == "true")
	}

	if startTime, ok := filters["start_time"]; ok && startTime != "" {
		query += " AND timestamp >= ?"
		args = append(args, startTime)
	}

	if endTime, ok := filters["end_time"]; ok && endTime != "" {
		query += " AND timestamp <= ?"
		args = append(args, endTime)
	}

	query += " ORDER BY timestamp DESC LIMIT ? OFFSET ?"
	pageSize, _ := strconv.Atoi(filters["page_size"])
	page, _ := strconv.Atoi(filters["page"])
	if pageSize <= 0 {
		pageSize = 50
	} else if pageSize > 100 {
		pageSize = 100
	}
	if page <= 0 {
		page = 1
	}
	args = append(args, pageSize, (page-1)*pageSize)

	rows, err := DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var results []map[string]interface{}
	for rows.Next() {
		var id int
		var email, ipAddress, timestamp string
		var success bool
		if err := rows.Scan(&id, &email, &ipAddress, &success, &timestamp); err != nil {
			return nil, err
		}
		results = append(results, map[string]interface{}{
			"id":         id,
			"email":      email,
			"ip_address": ipAddress,
			"success":    success,
			"timestamp":  timestamp,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// GetSystemConfig 获取系统配置
func GetSystemConfig() (map[string]string, error) {
	rows, err := DB.Query("SELECT key, value, description FROM system_config")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	config := make(map[string]string)
	for rows.Next() {
		var key, value, description string
		if err := rows.Scan(&key, &value, &description); err != nil {
			return nil, err
		}
		config[key] = value
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return config, nil
}

// SetSystemConfig 设置系统配置
func SetSystemConfig(key, value, description, updatedBy string) error {
	now := time.Now().UTC()
	_, err := DB.Exec(
		"INSERT OR REPLACE INTO system_config (key, value, description, updated_at, updated_by) VALUES (?, ?, ?, ?, ?)",
		key, value, description, now, updatedBy,
	)
	return err
}

// ============ Notification Management Functions ============

// CreateNotification 创建通知
func CreateNotification(userID int, ntype, title, content, priority string, expiresAt *time.Time) (int64, error) {
	now := time.Now().UTC()
	var expiresAtStr string
	if expiresAt != nil {
		expiresAtStr = expiresAt.Format("2006-01-02 15:04:05")
	}

	result, err := DB.Exec(
		`INSERT INTO notifications (user_id, type, title, content, priority, is_read, created_at, expires_at) 
		 VALUES (?, ?, ?, ?, ?, 0, ?, ?)`,
		userID, ntype, title, content, priority, now, expiresAtStr,
	)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

// GetNotificationsPaginated 分页获取通知
func GetNotificationsPaginated(userID int, page, pageSize int, filters map[string]string) ([]map[string]interface{}, int, error) {
	offset := (page - 1) * pageSize
	query := "SELECT count(*) FROM notifications WHERE user_id = ?"
	args := []interface{}{userID}

	// 应用过滤器
	if read, ok := filters["read"]; ok && read != "" {
		query += " AND is_read = ?"
		args = append(args, read == "true")
	}
	if ntype, ok := filters["type"]; ok && ntype != "" {
		query += " AND type = ?"
		args = append(args, ntype)
	}
	if priority, ok := filters["priority"]; ok && priority != "" {
		query += " AND priority = ?"
		args = append(args, priority)
	}

	var total int
	err := DB.QueryRow(query, args...).Scan(&total)
	if err != nil {
		return nil, 0, err
	}

	query = `SELECT id, user_id, type, title, content, priority, is_read, read_at, created_at, expires_at
	          FROM notifications WHERE user_id = ?`

	if read, ok := filters["read"]; ok && read != "" {
		query += " AND is_read = ?"
	}
	if ntype, ok := filters["type"]; ok && ntype != "" {
		query += " AND type = ?"
	}
	if priority, ok := filters["priority"]; ok && priority != "" {
		query += " AND priority = ?"
	}

	query += " ORDER BY created_at DESC LIMIT ? OFFSET ?"
	args = append(args, pageSize, offset)

	rows, err := DB.Query(query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	var results []map[string]interface{}
	for rows.Next() {
		var id int64
		var userIDInt int
		var ntype, title, content, priority string
		var isRead bool
		var readAt, createdAt sql.NullString
		var expiresAt sql.NullString

		if err := rows.Scan(&id, &userIDInt, &ntype, &title, &content, &priority, &isRead, &readAt, &createdAt, &expiresAt); err != nil {
			return nil, 0, err
		}

		results = append(results, map[string]interface{}{
			"id":       id,
			"user_id":  userIDInt,
			"type":     ntype,
			"title":    title,
			"content":  content,
			"priority": priority,
			"is_read":  isRead,
			"read_at": func() interface{} {
				if readAt.Valid {
					return readAt.String
				}
				return nil
			}(),
			"created_at": createdAt.String,
			"expires_at": func() interface{} {
				if expiresAt.Valid {
					return expiresAt.String
				}
				return nil
			}(),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	return results, total, nil
}

// MarkNotificationAsRead 标记通知为已读
func MarkNotificationAsRead(userID, notificationID int) error {
	now := time.Now().UTC()
	result, err := DB.Exec(
		"UPDATE notifications SET is_read = 1, read_at = ? WHERE id = ? AND user_id = ?",
		now, notificationID, userID,
	)
	if err != nil {
		return err
	}
	rowsAffected, _ := result.RowsAffected()
	if rowsAffected == 0 {
		return fmt.Errorf("通知不存在")
	}
	return nil
}

// MarkAllNotificationsAsRead 标记所有通知为已读
func MarkAllNotificationsAsRead(userID int) (int64, error) {
	now := time.Now().UTC()
	result, err := DB.Exec(
		"UPDATE notifications SET is_read = 1, read_at = ? WHERE user_id = ? AND is_read = 0",
		now, userID,
	)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// GetUnreadNotificationsCount 获取未读通知数量
func GetUnreadNotificationsCount(userID int, ntypes []string) (int, error) {
	query := "SELECT COUNT(*) FROM notifications WHERE user_id = ? AND is_read = 0"
	args := []interface{}{userID}

	if len(ntypes) > 0 {
		placeholders := make([]string, len(ntypes))
		for i := range ntypes {
			placeholders[i] = "?"
			args = append(args, ntypes[i])
		}
		query += " AND type IN (" + strings.Join(placeholders, ",") + ")"
	}

	var count int
	err := DB.QueryRow(query, args...).Scan(&count)
	if err != nil {
		return 0, err
	}
	return count, nil
}

// DeleteNotification 删除通知
func DeleteNotification(userID, notificationID int) error {
	result, err := DB.Exec("DELETE FROM notifications WHERE id = ? AND user_id = ?", notificationID, userID)
	if err != nil {
		return err
	}
	rowsAffected, _ := result.RowsAffected()
	if rowsAffected == 0 {
		return fmt.Errorf("通知不存在")
	}
	return nil
}

// ClearNotifications 清空通知
func ClearNotifications(userID int, olderThanDays int) (int64, error) {
	var condition string
	var args []interface{}

	if olderThanDays > 0 {
		cutoffDate := time.Now().UTC().AddDate(0, 0, -olderThanDays)
		condition = " AND created_at < ?"
		args = []interface{}{userID, cutoffDate.Format("2006-01-02 15:04:05")}
	} else {
		args = []interface{}{userID}
	}

	query := "DELETE FROM notifications WHERE user_id = ?" + condition
	result, err := DB.Exec(query, args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// CleanupExpiredNotifications 清理过期通知
func CleanupExpiredNotifications() (int64, error) {
	result, err := DB.Exec(
		"DELETE FROM notifications WHERE expires_at IS NOT NULL AND expires_at < ?",
		time.Now().UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// CleanupNotificationsOlderThan 清理创建时间超过 retentionDays 天的通知（保留期策略）
func CleanupNotificationsOlderThan(retentionDays int) (int64, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	result, err := DB.Exec(
		"DELETE FROM notifications WHERE datetime(created_at) < datetime('now', ?)",
		fmt.Sprintf("-%d days", retentionDays),
	)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// CleanupOldConflicts 清理超过保留期的同步冲突记录（conflicts 表只增不删会无限增长）
func CleanupOldConflicts(retentionDays int) (int64, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	result, err := DB.Exec(
		"DELETE FROM conflicts WHERE datetime(created_at) < datetime('now', ?)",
		fmt.Sprintf("-%d days", retentionDays),
	)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// GetNotificationByID 根据ID获取通知
func GetNotificationByID(userID, notificationID int) (map[string]interface{}, error) {
	var id int64
	var userIDInt int
	var ntype, title, content, priority string
	var isRead bool
	var readAt, createdAt sql.NullString
	var expiresAt sql.NullString

	err := DB.QueryRow(
		`SELECT id, user_id, type, title, content, priority, is_read, read_at, created_at, expires_at
		 FROM notifications WHERE id = ? AND user_id = ?`,
		notificationID, userID,
	).Scan(&id, &userIDInt, &ntype, &title, &content, &priority, &isRead, &readAt, &createdAt, &expiresAt)

	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("通知不存在")
		}
		return nil, err
	}

	return map[string]interface{}{
		"id":       id,
		"user_id":  userIDInt,
		"type":     ntype,
		"title":    title,
		"content":  content,
		"priority": priority,
		"is_read":  isRead,
		"read_at": func() interface{} {
			if readAt.Valid {
				return readAt.String
			}
			return nil
		}(),
		"created_at": createdAt.String,
		"expires_at": func() interface{} {
			if expiresAt.Valid {
				return expiresAt.String
			}
			return nil
		}(),
	}, nil
}
