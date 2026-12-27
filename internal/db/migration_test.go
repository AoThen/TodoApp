package db

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestLegacySyncMigration(t *testing.T) {
	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("INITIAL_ADMIN_EMAIL", "")
	t.Setenv("INITIAL_ADMIN_PASSWORD", "")
	for _, partial := range []bool{false, true} {
		name := "before change sequences"
		if partial {
			name = "existing cursor and unnumbered tasks"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy.db")
			legacy, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = legacy.Close() }()
			_, err = legacy.Exec(`
				CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT UNIQUE,
					password_hash TEXT, role TEXT DEFAULT 'user',
					failed_attempts INTEGER DEFAULT 0, locked_until DATETIME,
					must_change_password BOOLEAN DEFAULT 0,
					created_at DATETIME, updated_at DATETIME, token_valid_before DATETIME);
				CREATE TABLE tasks (id INTEGER PRIMARY KEY, user_id INTEGER,
					local_id TEXT, server_version INTEGER, title TEXT, description TEXT,
					status TEXT, priority TEXT, is_deleted BOOLEAN, updated_at DATETIME,
					last_modified DATETIME, due_at DATETIME, created_at DATETIME, completed_at DATETIME);
				CREATE TABLE conflicts (id INTEGER PRIMARY KEY, local_id TEXT, server_id INTEGER,
					reason TEXT, options TEXT, created_at DATETIME);
				CREATE TABLE sync_meta (user_id INTEGER PRIMARY KEY, last_sync_at DATETIME, last_server_version INTEGER);
				INSERT INTO users (id, email, role) VALUES (11, 'legacy11@example.com', 'user'), (12, 'legacy12@example.com', 'user');
				INSERT INTO tasks (id, user_id, server_version, title, status, is_deleted) VALUES
					(1, 11, 3, 'legacy active', 'todo', NULL), (2, 11, 4, 'legacy deleted', 'todo', 1),
					(3, 12, 1, 'other owner', 'todo', 0);
				INSERT INTO conflicts (id, local_id, reason) VALUES (1, 'legacy conflict', 'test');
			`)
			if err != nil {
				t.Fatal(err)
			}
			var cursor int64
			if partial {
				cursor = 20
				_, err := legacy.Exec(`
					ALTER TABLE tasks ADD COLUMN change_seq INTEGER NOT NULL DEFAULT 0;
					ALTER TABLE sync_meta ADD COLUMN last_change_seq INTEGER NOT NULL DEFAULT 0;
					INSERT INTO sync_meta (user_id, last_change_seq) VALUES (11, 20);
					INSERT INTO tasks (id, user_id, server_version, title, status, is_deleted, change_seq)
						VALUES (4, 11, 1, 'already numbered', 'todo', 0, 7);
				`)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := legacy.Close(); err != nil {
				t.Fatal(err)
			}

			for i := 0; i < 2; i++ { // restarting must not advance the watermarks again
				if err := InitDB(path); err != nil {
					t.Fatal(err)
				}
				changes, _, hasMore, err := GetTasksChangedSinceSeq(DB, 11, cursor)
				if err != nil || hasMore || len(changes) != 2 || changes[0]["title"] != "legacy active" ||
					changes[0]["is_deleted"] != false || changes[1]["title"] != "legacy deleted" || changes[1]["is_deleted"] != true {
					t.Fatalf("legacy changes = %v, %v", changes, err)
				}
				watermark, err := GetMaxChangeSeq(DB, 11)
				if err != nil || watermark != cursor+2 {
					t.Fatalf("watermark = %d, %v; want %d", watermark, err, cursor+2)
				}
				other, _, hasMore, err := GetTasksChangedSinceSeq(DB, 12, 0)
				if err != nil || hasMore || len(other) != 1 || other[0]["title"] != "other owner" {
					t.Fatalf("other owner changes = %v, %v", other, err)
				}
				if i == 1 {
					seq, err := AllocChangeSeq(DB, 11)
					if err != nil || seq != watermark+1 {
						t.Fatalf("next sequence = %d, %v", seq, err)
					}
				}
				if err := CloseDB(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestV2MigrationCleansLegacyDebt 验证 v2 迁移：孤儿任务清理、重复 change_seq 去重、
// 失效配置键删除、login_logs 外键移除（未知邮箱登录审计可写入）
func TestV2MigrationCleansLegacyDebt(t *testing.T) {
	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("INITIAL_ADMIN_EMAIL", "")
	t.Setenv("INITIAL_ADMIN_PASSWORD", "")
	path := filepath.Join(t.TempDir(), "legacy-v2.db")
	legacy, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = legacy.Close() }()
	_, err = legacy.Exec(`
		CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT UNIQUE,
			password_hash TEXT, role TEXT DEFAULT 'user',
			failed_attempts INTEGER DEFAULT 0, locked_until DATETIME,
			must_change_password BOOLEAN DEFAULT 0,
			created_at DATETIME, updated_at DATETIME, token_valid_before DATETIME);
		CREATE TABLE tasks (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER,
			local_id TEXT, server_version INTEGER, title TEXT, description TEXT,
			status TEXT, priority TEXT, is_deleted BOOLEAN, updated_at DATETIME,
			last_modified DATETIME, due_at DATETIME, created_at DATETIME, completed_at DATETIME,
			change_seq INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE login_logs (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT,
			ip_address TEXT, success BOOLEAN, timestamp DATETIME,
			FOREIGN KEY(email) REFERENCES users(email));
		CREATE TABLE system_config (key TEXT PRIMARY KEY, value TEXT, description TEXT,
			updated_at DATETIME, updated_by INTEGER);
		CREATE TABLE sync_meta (user_id INTEGER PRIMARY KEY, last_sync_at DATETIME,
			last_server_version INTEGER, last_change_seq INTEGER NOT NULL DEFAULT 0);
		INSERT INTO users (id, email, role) VALUES (1, 'a@example.com', 'user');
		INSERT INTO tasks (id, user_id, local_id, server_version, title, status, is_deleted, change_seq) VALUES
			(1, 1, 'dup-a', 1, 'dup a', 'todo', 0, 5),
			(2, 1, 'dup-b', 1, 'dup b', 'todo', 1, 5),
			(3, 99, 'orphan', 1, 'orphan', 'todo', 0, 6);
		INSERT INTO sync_meta (user_id, last_change_seq) VALUES (1, 5);
		INSERT INTO system_config (key, value, description) VALUES
			('max_login_attempts', '5', 'x'),
			('access_token_duration_minutes', '15', 'dead');
	`)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	if err := InitDB(path); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	defer func() { _ = CloseDB() }()

	// 重叠序列去重：游标 5 之后应能拉到被重新编号的 dup-b（未去重会被跳过）
	changed, _, hasMore, err := GetTasksChangedSinceSeq(DB, 1, 5)
	if err != nil || hasMore || len(changed) != 1 || changed[0]["local_id"] != "dup-b" {
		t.Fatalf("去重后游标 5 应只返回 dup-b，got %v hasMore=%v err=%v", changed, hasMore, err)
	}
	var orphans int
	if err := DB.QueryRow("SELECT COUNT(*) FROM tasks WHERE user_id = 99").Scan(&orphans); err != nil || orphans != 0 {
		t.Fatalf("孤儿任务应被清理，got count=%d err=%v", orphans, err)
	}
	var deadKeys int
	if err := DB.QueryRow("SELECT COUNT(*) FROM system_config WHERE key = 'access_token_duration_minutes'").Scan(&deadKeys); err != nil || deadKeys != 0 {
		t.Fatalf("失效配置键应被删除，got %d err=%v", deadKeys, err)
	}
	if err := LogLoginAttempt("nobody@example.com", "203.0.113.7", false); err != nil {
		t.Fatalf("未知邮箱登录审计应可写入（login_logs 外键已移除）: %v", err)
	}
	var version int
	// InitDB 同一事务内连跑 v2 债务清理与 v3 分类补装，最终版本号为 3
	if err := DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 3 {
		t.Fatalf("user_version 应为 3，got %d err=%v", version, err)
	}
}
