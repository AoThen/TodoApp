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
				CREATE TABLE tasks (id INTEGER PRIMARY KEY, user_id INTEGER,
					local_id TEXT, server_version INTEGER, title TEXT, description TEXT,
					status TEXT, priority TEXT, is_deleted BOOLEAN, updated_at DATETIME,
					last_modified DATETIME, due_at DATETIME, created_at DATETIME, completed_at DATETIME);
				CREATE TABLE conflicts (id INTEGER PRIMARY KEY, local_id TEXT, server_id INTEGER,
					reason TEXT, options TEXT, created_at DATETIME);
				CREATE TABLE sync_meta (user_id INTEGER PRIMARY KEY, last_sync_at DATETIME, last_server_version INTEGER);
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
				changes, err := GetTasksChangedSinceSeq(DB, 11, cursor)
				if err != nil || len(changes) != 2 || changes[0]["title"] != "legacy active" ||
					changes[0]["is_deleted"] != false || changes[1]["title"] != "legacy deleted" || changes[1]["is_deleted"] != true {
					t.Fatalf("legacy changes = %v, %v", changes, err)
				}
				watermark, err := GetMaxChangeSeq(DB, 11)
				if err != nil || watermark != cursor+2 {
					t.Fatalf("watermark = %d, %v; want %d", watermark, err, cursor+2)
				}
				other, err := GetTasksChangedSinceSeq(DB, 12, 0)
				if err != nil || len(other) != 1 || other[0]["title"] != "other owner" {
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
