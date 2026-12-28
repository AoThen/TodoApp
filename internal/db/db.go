package db

import (
	"database/sql"
	"errors"
	"fmt"
	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/bcrypt"
	"log"
	"os"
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
            category_id INTEGER NOT NULL DEFAULT 0,
            FOREIGN KEY(user_id) REFERENCES users(id)
        );`,
		// 用户自定义任务分类（工作/生活/其他…）：0 表示"未分类"（系统内置状态，非实体行）
		`CREATE TABLE IF NOT EXISTS categories (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            user_id INTEGER NOT NULL,
            name TEXT NOT NULL,
            color TEXT NOT NULL DEFAULT '',
            sort_order REAL NOT NULL DEFAULT 0,
            created_at DATETIME NOT NULL,
            updated_at DATETIME NOT NULL,
            UNIQUE(user_id, name),
            FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE
        );`,
		`CREATE INDEX IF NOT EXISTS idx_categories_user_id ON categories(user_id);`,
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
		// 历史库可能已有并发录入的重复值；先去重再建唯一索引（幂等）。
		`DELETE FROM tailnet_auth_keys WHERE id NOT IN (SELECT MIN(id) FROM tailnet_auth_keys GROUP BY key_value);`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_tailnet_keys_value ON tailnet_auth_keys(key_value);`,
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
		{"tasks", "category_id", "ALTER TABLE tasks ADD COLUMN category_id INTEGER NOT NULL DEFAULT 0"},
	}
	for _, c := range columns {
		if err := ensureColumn(tx, c.table, c.column, c.alter); err != nil {
			return err
		}
	}
	// 分类索引放在列迁移之后：存量库的 tasks 表此时才补上 category_id 列
	if _, err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_tasks_user_category ON tasks(user_id, category_id)"); err != nil {
		return err
	}
	if err := migrateChangeSequences(tx); err != nil {
		return fmt.Errorf("迁移同步序列: %w", err)
	}
	if err := migrateV2(tx); err != nil {
		return fmt.Errorf("迁移 v2: %w", err)
	}
	if err := migrateV3(tx); err != nil {
		return fmt.Errorf("迁移 v3: %w", err)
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

// migrateV3 一次性存量补装（user_version=3 门控，每个库文件仅执行一次）：
// 为所有尚无分类的用户补装默认三分类。新库/新用户走建表语句与 CreateUser 种子，
// 这里只负责升级前已存在的用户。一次性门控保证"用户主动删光分类"不会被重启复活
func migrateV3(tx *sql.Tx) error {
	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version >= 3 {
		return nil
	}
	now := time.Now().UTC()
	for _, c := range DefaultCategories() {
		// 按 (user_id,name) 作用域判重：同一用户逐条补装，先装的不影响后装的
		if _, err := tx.Exec(
			"INSERT OR IGNORE INTO categories (user_id, name, color, sort_order, created_at, updated_at) "+
				"SELECT u.id, ?, ?, ?, ?, ? FROM users u "+
				"WHERE NOT EXISTS (SELECT 1 FROM categories c WHERE c.user_id = u.id AND c.name = ?)",
			c.Name, c.Color, c.SortOrder, now, now, c.Name,
		); err != nil {
			return err
		}
	}
	_, err := tx.Exec("PRAGMA user_version = 3")
	return err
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
	// 初始管理员不经 db.CreateUser 漏斗，须在此补装默认分类（工作/生活/其他）
	adminID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if err := SeedDefaultCategories(tx, int(adminID)); err != nil {
		return err
	}
	if !production {
		// 复用同一 res 的 LastInsertId（同值），不再二次查询
		seq, err := AllocChangeSeq(tx, int(adminID))
		if err != nil {
			return err
		}
		// is_deleted 显式写 0：老库该列可能无 DEFAULT 0，依赖默认值会产生 NULL 行
		// server_version=1 与所有插入路径一致（0 是客户端"尚未确认"的语义）
		if _, err := tx.Exec("INSERT INTO tasks (user_id, local_id, server_version, title, status, is_deleted, created_at, updated_at, last_modified, change_seq) VALUES (?, 'sample-1', 1, 'Sample Task', 'todo', 0, ?, ?, ?, ?)", adminID, now, now, now, seq); err != nil {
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
