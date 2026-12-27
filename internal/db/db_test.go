package db

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 注意：db 测试使用内存 SQLite（:memory:），不依赖外部环境变量。

// setupTestDB 使用临时内存数据库初始化
func setupTestDB(t *testing.T) {
	t.Helper()
	// 显式固定为开发环境，避免外部 ENVIRONMENT=production 泄漏时
	// 触发首启管理员缺失的 fail-fast，导致测试误挂
	t.Setenv("ENVIRONMENT", "development")
	if err := InitDB(":memory:"); err != nil {
		t.Fatalf("初始化测试数据库失败: %v", err)
	}
	// 关闭并清空，避免 seed 影响
	_ = DB.Close()
	if err := InitDB(":memory:"); err != nil {
		t.Fatalf("重新初始化测试数据库失败: %v", err)
	}
}

func createTestUser(t *testing.T, email, role string) int64 {
	t.Helper()
	id, err := CreateUser(email, "StrongP@ss123", role)
	if err != nil {
		t.Fatalf("创建测试用户 %s 失败: %v", email, err)
	}
	return id
}

// TestUpdateTaskFullOwnership 验证用户不能更新其他用户的任务（越权防护）
func TestUpdateTaskFullOwnership(t *testing.T) {
	setupTestDB(t)

	userA := createTestUser(t, "a@test.com", "user")
	userB := createTestUser(t, "b@test.com", "user")

	// 用户A创建任务
	taskID, err := CreateTask(int(userA), "local-a-1", "任务A")
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	// 用户A更新自己的任务：应成功
	if err := UpdateTaskFull(taskID, int(userA), "任务A-更新", "", "todo", "high", "", false, nil); err != nil {
		t.Errorf("用户A更新自己的任务应成功，got: %v", err)
	}

	// 用户B尝试更新用户A的任务：应失败（越权防护）
	if err := UpdateTaskFull(taskID, int(userB), "恶意修改", "", "done", "low", "", false, nil); err == nil {
		t.Error("用户B更新用户A的任务应被拒绝，但未报错")
	}

	// 验证任务仍归用户A所有且未被修改
	task, err := GetTaskByID(taskID, int(userA))
	if err != nil {
		t.Fatalf("获取任务失败: %v", err)
	}
	if task["title"] != "任务A-更新" {
		t.Errorf("任务标题被非法修改，got %v", task["title"])
	}
}

// TestDeleteTaskOwnership 验证用户不能删除其他用户的任务（越权防护）
func TestDeleteTaskOwnership(t *testing.T) {
	setupTestDB(t)

	userA := createTestUser(t, "a@test.com", "user")
	userB := createTestUser(t, "b@test.com", "user")

	taskID, err := CreateTask(int(userA), "local-a-2", "任务A2")
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	// 用户B尝试删除用户A的任务：应失败（越权防护）
	if err := DeleteTask(taskID, int(userB)); err == nil {
		t.Error("用户B删除用户A的任务应被拒绝，但未报错")
	}

	// 用户A删除自己的任务：应成功
	if err := DeleteTask(taskID, int(userA)); err != nil {
		t.Errorf("用户A删除自己的任务应成功，got: %v", err)
	}

	// 验证任务已软删除
	task, err := GetTaskByID(taskID, int(userA))
	if err != nil {
		t.Fatalf("获取任务失败: %v", err)
	}
	if task["is_deleted"] != true {
		t.Errorf("任务应被软删除，got %v", task["is_deleted"])
	}
}

// TestDeleteTaskNonexistent 验证删除不存在或不属于用户的任务返回错误
func TestDeleteTaskNonexistent(t *testing.T) {
	setupTestDB(t)

	userA := createTestUser(t, "a@test.com", "user")

	// 删除不存在的任务ID：应返回错误
	if err := DeleteTask(99999, int(userA)); err == nil {
		t.Error("删除不存在的任务应返回错误")
	}

	// 删除不存在用户的任务：应返回错误
	if err := DeleteTask(1, 99999); err == nil {
		t.Error("删除不存在用户的任务应返回错误")
	}
}

// TestUpdateTaskFullDueAt 验证 due_at 的更新与清除语义
func TestUpdateTaskFullDueAt(t *testing.T) {
	setupTestDB(t)

	userID := createTestUser(t, "due@test.com", "user")
	taskID, err := CreateTask(int(userID), "local-due-1", "带截止任务")
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	// 不传 due_at（hasDueAt=false）：保持为空
	if err := UpdateTaskFull(taskID, int(userID), "改标题", "", "todo", "high", "", false, nil); err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	task, err := GetTaskByID(taskID, int(userID))
	if err != nil {
		t.Fatalf("获取任务失败: %v", err)
	}
	if task["due_at"] != "" {
		t.Errorf("未传 due_at 时应保持为空, got %v", task["due_at"])
	}

	// 传 due_at：设置截止日期
	if err := UpdateTaskFull(taskID, int(userID), "", "", "", "", "2026-12-01", true, nil); err != nil {
		t.Fatalf("设置 due_at 失败: %v", err)
	}
	task, err = GetTaskByID(taskID, int(userID))
	if err != nil {
		t.Fatalf("获取任务失败: %v", err)
	}
	// due_at 列声明为 DATETIME，go-sqlite3 读出时会把纯日期规范化为 RFC3339（2026-12-01T00:00:00Z），语义等价
	dueAtStr, _ := task["due_at"].(string)
	if !strings.HasPrefix(dueAtStr, "2026-12-01") {
		t.Errorf("due_at 应为 2026-12-01, got %v", task["due_at"])
	}

	// 传空串（hasDueAt=true）：清除截止日期
	if err := UpdateTaskFull(taskID, int(userID), "", "", "", "", "", true, nil); err != nil {
		t.Fatalf("清除 due_at 失败: %v", err)
	}
	task, err = GetTaskByID(taskID, int(userID))
	if err != nil {
		t.Fatalf("获取任务失败: %v", err)
	}
	if task["due_at"] != "" {
		t.Errorf("空串应清除 due_at, got %v", task["due_at"])
	}
}

// TestGetTasksFilteredSearch 验证任务搜索：FTS 可用时走全文索引，否则走 LIKE，两者结果应一致
func TestGetTasksFilteredSearch(t *testing.T) {
	setupTestDB(t)

	userID := createTestUser(t, "search@test.com", "user")
	otherID := createTestUser(t, "search-other@test.com", "user")

	if _, err := CreateTask(int(userID), "local-search-1", "购买牛奶"); err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	descID, err := CreateTask(int(userID), "local-search-2", "写周报")
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	// 描述中包含关键词，验证描述命中
	if err := UpdateTaskFull(descID, int(userID), "", "午餐计划包含牛奶曲奇", "", "", "", false, nil); err != nil {
		t.Fatalf("更新描述失败: %v", err)
	}
	if _, err := CreateTask(int(userID), "local-search-3", "无关任务"); err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	if _, err := CreateTask(int(otherID), "local-search-4", "牛奶另一用户"); err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	// 标题+描述命中（2 字词短于 trigram 最小长度，自动退回 LIKE；FTS 可用时同样成立）
	_, total, err := GetTasksFiltered(int(userID), 1, 20, "", "", "", "牛奶", "created_at", "desc")
	if err != nil {
		t.Fatalf("搜索失败: %v", err)
	}
	if total != 2 {
		t.Errorf("搜索“牛奶”应命中 2 条(标题+描述), got %d (FTS可用=%v)", total, FTSAvailable())
	}

	// 标题命中
	_, total, err = GetTasksFiltered(int(userID), 1, 20, "", "", "", "周报", "created_at", "desc")
	if err != nil {
		t.Fatalf("搜索失败: %v", err)
	}
	if total != 1 {
		t.Errorf("搜索“周报”应命中 1 条, got %d", total)
	}

	// 无命中
	_, total, err = GetTasksFiltered(int(userID), 1, 20, "", "", "", "不存在的关键词", "created_at", "desc")
	if err != nil {
		t.Fatalf("搜索失败: %v", err)
	}
	if total != 0 {
		t.Errorf("搜索不存在的词应命中 0 条, got %d", total)
	}

	// 用户隔离：其他用户的同名任务不可见
	_, total, err = GetTasksFiltered(int(otherID), 1, 20, "", "", "", "另一用户", "created_at", "desc")
	if err != nil {
		t.Fatalf("搜索失败: %v", err)
	}
	if total != 1 {
		t.Errorf("用户隔离搜索应命中 1 条, got %d", total)
	}
	_, total, err = GetTasksFiltered(int(otherID), 1, 20, "", "", "", "写周报", "created_at", "desc")
	if err != nil {
		t.Fatalf("搜索失败: %v", err)
	}
	if total != 0 {
		t.Errorf("其他用户不应搜到用户任务, got %d", total)
	}
}

// 搜索词中的 LIKE 通配符按字面量处理，不能匹配全表
func TestGetTasksFilteredSearchWildcards(t *testing.T) {
	setupTestDB(t)
	userID := int(createTestUser(t, "wildcard@test.com", "user"))
	if _, err := CreateTask(userID, "wild-1", "普通任务"); err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if _, err := CreateTask(userID, "wild-2", "含%百分号任务"); err != nil {
		t.Fatalf("创建失败: %v", err)
	}

	// "%" 作为通配符时会命中全部任务；转义后仅命中含该字符的那条
	_, total, err := GetTasksFiltered(userID, 1, 20, "", "", "", "%", "created_at", "desc")
	if err != nil {
		t.Fatalf("搜索失败: %v", err)
	}
	if total != 1 {
		t.Errorf("搜索 %% 应仅命中含该字符的 1 条, got %d", total)
	}

	_, total, err = GetTasksFiltered(userID, 1, 20, "", "", "", "_", "created_at", "desc")
	if err != nil {
		t.Fatalf("搜索失败: %v", err)
	}
	if total != 0 {
		t.Errorf("搜索 _ 应命中 0 条, got %d", total)
	}
}

// TestWritePathsBumpServerVersion 回归：REST 更新/软删必须递增 server_version，
// 否则其他设备的 delta sync 命中"CV==oldVer 正常更新"分支静默覆盖且不记冲突
func TestWritePathsBumpServerVersion(t *testing.T) {
	setupTestDB(t)

	uid := int(createTestUser(t, "bump@test.com", "user"))
	taskID, err := CreateTask(uid, "bump-1", "版本测试")
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	versionOf := func() int64 {
		t.Helper()
		task, gerr := GetTaskByID(taskID, uid)
		if gerr != nil {
			t.Fatalf("获取任务失败: %v", gerr)
		}
		v, ok := task["server_version"].(int64)
		if !ok {
			t.Fatalf("server_version 类型异常: %T", task["server_version"])
		}
		return v
	}

	before := versionOf()

	if err := UpdateTaskFull(taskID, uid, "版本测试-改", "", "done", "low", "", false, nil); err != nil {
		t.Fatalf("UpdateTaskFull 失败: %v", err)
	}
	if got := versionOf(); got != before+1 {
		t.Errorf("UpdateTaskFull 应递增 server_version: %d -> %d", before, got)
	}

	afterUpdate := versionOf()
	if err := DeleteTask(taskID, uid); err != nil {
		t.Fatalf("DeleteTask 失败: %v", err)
	}
	if got := versionOf(); got != afterUpdate+1 {
		t.Errorf("DeleteTask 软删应递增 server_version: %d -> %d", afterUpdate, got)
	}
}

// TestUpdateTaskFullEmptyBumpsVersion 边界：全部字段跳过（只更新时间戳）时
// server_version 仍须自增，避免"空 PATCH 不改版本"导致跨设备冲突判定失效
func TestUpdateTaskFullEmptyBumpsVersion(t *testing.T) {
	setupTestDB(t)

	uid := int(createTestUser(t, "bump-empty@test.com", "user"))
	taskID, err := CreateTask(uid, "bump-empty", "空字段测试")
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	versionOf := func() int64 {
		task, gerr := GetTaskByID(taskID, uid)
		if gerr != nil {
			t.Fatalf("获取任务失败: %v", gerr)
		}
		v, ok := task["server_version"].(int64)
		if !ok {
			t.Fatalf("server_version 类型异常: %T", task["server_version"])
		}
		return v
	}

	before := versionOf()
	// 全空字段调用：dynamic SET 只剩 server_version/updated_at/last_modified
	if err := UpdateTaskFull(taskID, uid, "", "", "", "", "", false, nil); err != nil {
		t.Fatalf("全空字段 UpdateTaskFull 失败: %v", err)
	}
	if got := versionOf(); got != before+1 {
		t.Errorf("全空字段更新仍应递增 server_version: %d -> %d", before, got)
	}
}

// TestRecordFailedLoginDoesNotExtendActiveLock 锁定期间不得延长锁定时间（防锁定 DoS）；
// 锁定过期后计数清零，必须重新累积满 maxAttempts 次失败才再次武装锁定
// （防过期后 1 次失败即无限续锁）
func TestRecordFailedLoginDoesNotExtendActiveLock(t *testing.T) {
	setupTestDB(t)
	uid := createTestUser(t, "lock-dod@test.com", "user")

	readState := func() (string, int) {
		var v sql.NullString
		var attempts int
		if err := DB.QueryRow("SELECT locked_until, COALESCE(failed_attempts,0) FROM users WHERE id=?", uid).Scan(&v, &attempts); err != nil {
			t.Fatalf("读取锁定状态失败: %v", err)
		}
		return v.String, attempts
	}

	// 场景1：账户已处于活跃锁定（locked_until 为未来时间）：失败尝试不得延长
	_, _ = DB.Exec("UPDATE users SET failed_attempts = 5, locked_until = '2099-01-01 00:00:00' WHERE id=?", uid)
	if err := RecordFailedLogin("lock-dod@test.com", 5, 30*time.Minute); err != nil {
		t.Fatalf("RecordFailedLogin 失败: %v", err)
	}
	if got, _ := readState(); !strings.Contains(got, "2099") {
		t.Errorf("活跃锁定不应被延长, locked_until = %q", got)
	}

	// 场景2：锁定已过期：清零重计，单次失败不得立即续锁
	_, _ = DB.Exec("UPDATE users SET failed_attempts = 5, locked_until = '2000-01-01 00:00:00' WHERE id=?", uid)
	if err := RecordFailedLogin("lock-dod@test.com", 5, 30*time.Minute); err != nil {
		t.Fatalf("RecordFailedLogin 失败: %v", err)
	}
	if got, attempts := readState(); got != "" || attempts != 1 {
		t.Errorf("锁定过期后单次失败应清零重计而非立即续锁, locked_until=%q attempts=%d", got, attempts)
	}

	// 场景3：过期后再累积满 maxAttempts 次失败才重新武装锁定
	for i := 0; i < 4; i++ {
		if err := RecordFailedLogin("lock-dod@test.com", 5, 30*time.Minute); err != nil {
			t.Fatalf("RecordFailedLogin 失败: %v", err)
		}
	}
	if got, attempts := readState(); got == "" || attempts != 5 {
		t.Errorf("重新累积满阈值后应再次武装锁定, locked_until=%q attempts=%d", got, attempts)
	}
}

// TestBatchDeleteAssignsUniqueChangeSeq 验证批量软删除为每条任务分配独立变更序列，
// 避免共享序列在分页拉取（change_seq > cursor）跨页边界时漏下发
func TestBatchDeleteAssignsUniqueChangeSeq(t *testing.T) {
	setupTestDB(t)
	uid := createTestUser(t, "batch-seq@example.com", "user")
	t1, err := CreateTask(int(uid), "bd-1", "任务1")
	if err != nil {
		t.Fatal(err)
	}
	t2, err := CreateTask(int(uid), "bd-2", "任务2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := BatchDeleteTasks(int(uid), []int64{t1, t2}); err != nil {
		t.Fatalf("批量删除失败: %v", err)
	}
	var distinct, total int
	if err := DB.QueryRow("SELECT COUNT(DISTINCT change_seq), COUNT(*) FROM tasks WHERE user_id = ? AND is_deleted = 1", uid).Scan(&distinct, &total); err != nil {
		t.Fatal(err)
	}
	if total != 2 || distinct != 2 {
		t.Fatalf("批量删除任务应各有独立 change_seq，got total=%d distinct=%d", total, distinct)
	}
}

// TestGetTasksChangedSinceSeqPagination 验证超过单页上限的增量拉取：
// 首批发满（hasMore=true）且批头序列推进，续拉拿到余量且无更多
func TestGetTasksChangedSinceSeqPagination(t *testing.T) {
	setupTestDB(t)
	uid := int(createTestUser(t, "page-test@example.com", "user"))
	now := time.Now().UTC()
	tx, err := DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < SyncFetchPageLimit+5; i++ {
		seq, err := AllocChangeSeq(tx, uid)
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if _, err := tx.Exec(
			"INSERT INTO tasks (user_id, local_id, server_version, title, status, is_deleted, created_at, updated_at, last_modified, change_seq) VALUES (?, ?, 1, ?, 'todo', 0, ?, ?, ?, ?)",
			uid, fmt.Sprintf("page-%d", i), "task", now, now, now, seq,
		); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	first, batchMax, hasMore, err := GetTasksChangedSinceSeq(DB, uid, 0)
	if err != nil || !hasMore || len(first) != SyncFetchPageLimit || batchMax != int64(SyncFetchPageLimit) {
		t.Fatalf("首批应满页且 hasMore=true, len=%d batchMax=%d hasMore=%v err=%v", len(first), batchMax, hasMore, err)
	}
	rest, _, hasMore2, err := GetTasksChangedSinceSeq(DB, uid, batchMax)
	if err != nil || hasMore2 || len(rest) != 5 {
		t.Fatalf("续拉应返回余量 5 条且无更多, len=%d hasMore=%v err=%v", len(rest), hasMore2, err)
	}
}
