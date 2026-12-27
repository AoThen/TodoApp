package db

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestCategoryCrud 分类增删改查基础语义
func TestCategoryCrud(t *testing.T) {
	setupTestDB(t)
	user := int(createTestUser(t, "{{EMAIL_cat_crud}}", "user"))

	// 新用户创建时已种子默认三分类
	list, err := GetCategories(DB, user)
	if err != nil {
		t.Fatalf("获取分类失败: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("新用户应预装 3 个默认分类, got %d", len(list))
	}

	created, err := CreateCategory(user, "健身")
	if err != nil {
		t.Fatalf("创建分类失败: %v", err)
	}
	if created.Color == "" {
		t.Error("新分类应由服务端分配颜色")
	}

	// 同名拒绝（含首尾空白归一）
	if _, err := CreateCategory(user, "健身 "); !errors.Is(err, ErrCategoryExists) {
		t.Errorf("同名分类应报 ErrCategoryExists, got %v", err)
	}
	if _, err := CreateCategory(user, "  "); !errors.Is(err, ErrCategoryNameEmpty) {
		t.Errorf("空白分类名应报 ErrCategoryNameEmpty, got %v", err)
	}
	if _, err := CreateCategory(user, "一二三四五六七八九十一二三四五六七八九十一"); !errors.Is(err, ErrCategoryNameTooLong) {
		t.Errorf("超长分类名应报 ErrCategoryNameTooLong, got %v", err)
	}
	// 按字符（非字节）计数：20 个中文字符恰好合法，第 21 个才拒绝
	if _, err := CreateCategory(user, "一二三四五六七八九十一二三四五六七八九十"); err != nil {
		t.Errorf("20 个中文字符的分类名应合法（按字符计长）, got %v", err)
	}

	// 更名：成功 / 撞名 / 不存在
	renamed, err := RenameCategory(user, created.ID, "跑步")
	if err != nil {
		t.Fatalf("更名失败: %v", err)
	}
	if renamed.Name != "跑步" || renamed.Color != created.Color {
		t.Errorf("更名后应保留颜色与 ID: %v", renamed)
	}
	if _, err := RenameCategory(user, created.ID, "工作"); !errors.Is(err, ErrCategoryExists) {
		t.Errorf("更名撞已有名应报 ErrCategoryExists, got %v", err)
	}
	if _, err := RenameCategory(user, 999999, "x"); !errors.Is(err, ErrCategoryNotFound) {
		t.Errorf("不存在的分类应报 ErrCategoryNotFound, got %v", err)
	}
	// 404 优先于 409：目标不存在时即使目标名与已有分类重名也报不存在
	if _, err := RenameCategory(user, 999999, "工作"); !errors.Is(err, ErrCategoryNotFound) {
		t.Errorf("不存在分类的重命名应先报 ErrCategoryNotFound, got %v", err)
	}

	// 越权：用户 B 操作用户 A 的分类
	userB := int(createTestUser(t, "{{EMAIL_cat_crud_b}}", "user"))
	other, err := GetCategories(DB, userB)
	if err != nil {
		t.Fatalf("获取用户B分类失败: %v", err)
	}
	if len(other) != 3 {
		t.Fatalf("用户B应独立预装 3 个分类, got %d", len(other))
	}
	if _, err := RenameCategory(userB, created.ID, "hax"); !errors.Is(err, ErrCategoryNotFound) {
		t.Errorf("越权重命名应报 ErrCategoryNotFound, got %v", err)
	}
	if _, err := DeleteCategory(userB, created.ID); !errors.Is(err, ErrCategoryNotFound) {
		t.Errorf("越权删除应报 ErrCategoryNotFound, got %v", err)
	}

	// 删除：不存在报 ErrCategoryNotFound
	if _, err := DeleteCategory(user, 999999); !errors.Is(err, ErrCategoryNotFound) {
		t.Errorf("删除不存在分类应报 ErrCategoryNotFound, got %v", err)
	}

	if n, err := DeleteCategory(user, created.ID); err != nil || n != 0 {
		t.Errorf("空分类删除应归零任务数为 0, got n=%d err=%v", n, err)
	}
}

// TestCategoryDeleteReassignsTasks 删除分类：其下任务归"未分类"，且每个任务独立变更序列
// （多任务共享序列会在分页拉取 change_seq > cursor 的页边界被跳过——批量删除同语义）
func TestCategoryDeleteReassignsTasks(t *testing.T) {
	setupTestDB(t)
	user := int(createTestUser(t, "{{EMAIL_cat_reassign}}", "user"))

	cat, err := CreateCategory(user, "项目")
	if err != nil {
		t.Fatalf("创建分类失败: %v", err)
	}
	// 建 3 个归入该分类的任务（走 CreateTaskFull 分类参数）
	ids := make([]int64, 0, 3)
	for i := 0; i < 3; i++ {
		id, err := CreateTaskFull(user, "cat-reassign-"+string(rune('a'+i)), "任务", "", "todo", "medium", "", cat.ID)
		if err != nil {
			t.Fatalf("建任务失败: %v", err)
		}
		ids = append(ids, id)
	}
	// 基线水位
	maxBefore, err := GetMaxChangeSeq(DB, user)
	if err != nil {
		t.Fatalf("读水位失败: %v", err)
	}

	n, err := DeleteCategory(user, cat.ID)
	if err != nil {
		t.Fatalf("删除分类失败: %v", err)
	}
	if n != 3 {
		t.Errorf("应归零 3 个任务, got %d", n)
	}
	// 任务归"未分类"
	for _, id := range ids {
		var catID int64
		if err := DB.QueryRow("SELECT category_id FROM tasks WHERE id = ?", id).Scan(&catID); err != nil {
			t.Fatalf("读任务分类失败: %v", err)
		}
		if catID != 0 {
			t.Errorf("任务 %d 应归未分类(0), got %d", id, catID)
		}
	}
	// 每个归零任务拿到水位之上的独立序列（不共享，防分页跳漏）
	var distinct, total int
	if err := DB.QueryRow(
		"SELECT COUNT(DISTINCT change_seq), COUNT(*) FROM tasks WHERE user_id = ? AND category_id = 0 AND change_seq > ?",
		user, maxBefore,
	).Scan(&distinct, &total); err != nil {
		t.Fatalf("统计归零序列失败: %v", err)
	}
	if total != 3 || distinct != 3 {
		t.Errorf("归零任务应各占一个独立变更序列: total=%d distinct=%d", total, distinct)
	}
	// 分类行已删除
	if exists, err := CategoryExistsForUser(DB, user, cat.ID); err != nil || exists {
		t.Errorf("分类应已删除: exists=%v err=%v", exists, err)
	}
}

// TestCategoryLimit 分类上限（MaxCategories）：触顶拒绝新增
func TestCategoryLimit(t *testing.T) {
	setupTestDB(t)
	user := int(createTestUser(t, "{{EMAIL_cat_limit}}", "user"))

	for i := 3; i < MaxCategories; i++ {
		if _, err := CreateCategory(user, "分类"+string(rune('A'+(i-3)))); err != nil {
			t.Fatalf("建第 %d 个分类失败: %v", i+1, err)
		}
	}
	if _, err := CreateCategory(user, "超限"); !errors.Is(err, ErrCategoryLimit) {
		t.Errorf("触顶新增应报 ErrCategoryLimit, got %v", err)
	}
}

// TestSeedDefaultCategoriesIdempotent 默认分类补装幂等：已有同名分类不受影响
func TestSeedDefaultCategoriesIdempotent(t *testing.T) {
	setupTestDB(t)
	user := int(createTestUser(t, "{{EMAIL_cat_seed}}", "user"))
	if err := SeedDefaultCategories(DB, user); err != nil {
		t.Fatalf("补装默认分类失败: %v", err)
	}
	list, err := GetCategories(DB, user)
	if err != nil {
		t.Fatalf("获取分类失败: %v", err)
	}
	if len(list) != 3 {
		t.Errorf("补装后仍应为 3 个默认分类, got %d", len(list))
	}
}

// TestMigrateV3BackfillsExistingUsers 存量用户补装（模拟升级场景：
// 手动压低 user_version 至 2、造一个无分类的存量用户，重跑 migrateV3）
func TestMigrateV3BackfillsExistingUsers(t *testing.T) {
	setupTestDB(t)
	legacyUser := int(createTestUser(t, "{{EMAIL_cat_legacy}}", "user"))
	// 清空其种子分类，模拟升级前"无分类"的存量用户
	if _, err := DB.Exec("DELETE FROM categories WHERE user_id = ?", legacyUser); err != nil {
		t.Fatalf("清空分类失败: %v", err)
	}
	// 门控回退到 v2 后重跑一次性补装
	if _, err := DB.Exec("PRAGMA user_version = 2"); err != nil {
		t.Fatalf("回退 user_version 失败: %v", err)
	}
	tx, err := DB.Begin()
	if err != nil {
		t.Fatalf("开始事务失败: %v", err)
	}
	if err := migrateV3(tx); err != nil {
		t.Fatalf("migrateV3 失败: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	list, err := GetCategories(DB, legacyUser)
	if err != nil {
		t.Fatalf("获取存量用户分类失败: %v", err)
	}
	if len(list) != 3 {
		t.Errorf("存量用户应被补装 3 个默认分类, got %d", len(list))
	}
	// 幂等：再跑一次（user_version 已是 3）不应报错也不应重复补装
	tx, err = DB.Begin()
	if err != nil {
		t.Fatalf("开启事务失败: %v", err)
	}
	if err := migrateV3(tx); err != nil {
		_ = tx.Rollback()
		t.Errorf("user_version>=3 时 migrateV3 应直接跳过: %v", err)
	} else if err := tx.Commit(); err != nil {
		t.Fatalf("提交事务失败: %v", err)
	}
	if list2, _ := GetCategories(DB, legacyUser); len(list2) != 3 {
		t.Errorf("重复执行不应产生更多分类, got %d", len(list2))
	}
}

// TestCategoryTaskReadPaths 任务读写路径均携带 category_id（REST/同步/导出/回收站快照）
func TestCategoryTaskReadPaths(t *testing.T) {
	setupTestDB(t)
	user := int(createTestUser(t, "{{EMAIL_cat_paths}}", "user"))
	cat, err := CreateCategory(user, "出差")
	if err != nil {
		t.Fatalf("创建分类失败: %v", err)
	}
	id, err := CreateTaskFull(user, "cat-path-1", "出差任务", "", "todo", "medium", "", cat.ID)
	if err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	// 单查
	task, err := GetTaskByID(id, user)
	if err != nil {
		t.Fatalf("单查失败: %v", err)
	}
	if task["category_id"] != cat.ID {
		t.Errorf("单查应带 category_id=%d, got %v", cat.ID, task["category_id"])
	}
	// 过滤查询：指定分类命中；"0" 未分类不命中；缺省全量
	catFilter := fmt.Sprintf("%d", cat.ID)
	if tasks, total, err := GetTasksFiltered(user, 1, 20, "", "", catFilter, "", "created_at", "desc"); err != nil || total != 1 {
		t.Errorf("分类过滤应命中 1 条: total=%d err=%v", total, err)
	} else {
		_ = tasks
	}
	if _, total, err := GetTasksFiltered(user, 1, 20, "", "", "0", "", "created_at", "desc"); err != nil || total != 0 {
		t.Errorf("未分类过滤应 0 条: total=%d err=%v", total, err)
	}
	if _, total, err := GetTasksFiltered(user, 1, 20, "", "", "", "", "created_at", "desc"); err != nil || total != 1 {
		t.Errorf("缺省分类应全量: total=%d err=%v", total, err)
	}
	// 非法分类值（非数字）保证空结果
	if _, total, err := GetTasksFiltered(user, 1, 20, "", "", "abc", "", "created_at", "desc"); err != nil || total != 0 {
		t.Errorf("非数字分类应空结果: total=%d err=%v", total, err)
	}
	// 回收站快照携带 category_id
	if err := DeleteTask(id, user); err != nil {
		t.Fatalf("软删失败: %v", err)
	}
	var snap string
	if err := DB.QueryRow("SELECT task_data FROM deleted_tasks WHERE task_id = ?", id).Scan(&snap); err != nil {
		t.Fatalf("读回收站失败: %v", err)
	}
	if !strings.Contains(snap, `"category_id":`) {
		t.Errorf("回收站快照应携带 category_id: %s", snap)
	}
	// 恢复后分类还原
	if err := RestoreDeletedTask(id, user); err != nil {
		t.Fatalf("恢复失败: %v", err)
	}
	if task, err := GetTaskByID(id, user); err != nil || task["category_id"] != cat.ID {
		t.Errorf("恢复后分类应还原为 %d, got %v err=%v", cat.ID, task["category_id"], err)
	}
}
