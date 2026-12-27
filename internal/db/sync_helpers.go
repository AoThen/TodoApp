package db

import (
	"database/sql"
	"time"
)

// DBTX 事务与连接的公共接口：*sql.DB 与 *sql.Tx 均满足。
// 同步路径通过它把操作绑定到调用方事务，避免"事务内走全局连接"的假事务问题。
type DBTX interface {
	Exec(query string, args ...interface{}) (sql.Result, error)
	Query(query string, args ...interface{}) (*sql.Rows, error)
	QueryRow(query string, args ...interface{}) *sql.Row
}

// GetTaskForSync 获取任务用于同步检查（按 user_id 校验归属，防止越权访问他人任务）。
// 返回 priority 供 update 合并时兜底：客户端 delta 可能不带 priority（如仅拖拽排序），
// 服务端必须保持原值而不是重置为默认值；completedAt 供"完成时间服务端推导"取旧值；
// categoryID 供 update 缺省保持原值（客户端全量快照一般携带，缺省/旧客户端保持服务端值）
func GetTaskForSync(q DBTX, userID int, taskID int64) (int, string, string, string, string, int64, bool, string, error) {
	var serverVersion int
	var title, description, status, priority string
	var categoryID int64
	var isDeleted bool
	var completedAt sql.NullString

	err := q.QueryRow(
		"SELECT server_version, title, description, status, COALESCE(priority,'medium'), COALESCE(category_id,0), is_deleted, COALESCE(completed_at,'') FROM tasks WHERE id = ? AND user_id = ?",
		taskID, userID,
	).Scan(&serverVersion, &title, &description, &status, &priority, &categoryID, &isDeleted, &completedAt)

	return serverVersion, title, description, status, priority, categoryID, isDeleted, completedAt.String, err
}

// TaskExistsByLocalID 检查local_id是否存在（限定当前用户）
func TaskExistsByLocalID(q DBTX, userID int, localID string) (int64, string, error) {
	var taskID int64
	var title string

	err := q.QueryRow(
		"SELECT id, title FROM tasks WHERE local_id = ? AND user_id = ?",
		localID, userID,
	).Scan(&taskID, &title)

	return taskID, title, err
}

// RecordConflict 记录冲突到数据库（带用户归属；事务提交后调用，走全局连接）
func RecordConflict(userID int, localID string, serverID int64, reason string, optionsJSON string) error {
	_, err := DB.Exec(
		"INSERT INTO conflicts (user_id, local_id, server_id, reason, options, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		userID, localID, serverID, reason, optionsJSON, time.Now().UTC(),
	)
	return err
}

// TaskExtraFields 同步更新中"显式携带才更新"的扩展字段；
// 指针为 nil 表示本次不更新该字段（保持服务端原值）
type TaskExtraFields struct {
	SortOrder          *float64
	RecurrenceType     *string
	RecurrenceSeriesID *string
	// Category 任务分类 ID（0 = 归未分类）；nil 表示本次不更新
	Category *int64
}

// UpdateTaskWithVersion 更新任务并增加版本号（校验归属；q 传事务以纳入原子提交）
// dueAt 非 nil 时一并更新 due_at（空串表示清除）；nil 表示保持原值
// completedAt 非 nil 时一并更新 completed_at（空串表示清除）；nil 表示保持原值。
// 完成时间由服务端按状态迁移推导（唯一事实源），客户端携带的值一律忽略：
// 非 done → done 记 now；done → 非 done 清 NULL；done → done 保留原值
// extra 非 nil 时按指针是否为 nil 决定是否更新手动排序/循环任务字段
// 当传入 oldVer > 0 时启用乐观锁：WHERE 条件含 server_version=oldVer，
// RowsAffected==0 表示并发修改过，返回 ErrConflict 由调用方决定处理策略
func UpdateTaskWithVersion(q DBTX, userID int, taskID int64, title, description, status, priority string, dueAt *string, completedAt *string, newVer int, extra *TaskExtraFields, oldVer int) error {
	now := time.Now().UTC()
	// 变更序列在调用方事务内分配：整个事务回滚时序列随之撤销。
	// 乐观锁冲突分支（不整体回滚）会留下个别空洞——空洞对拉取无害：
	// 客户端游标是"已见最大序列"，空洞只是跳过缺失编号，不会漏变更
	seq, err := AllocChangeSeq(q, userID)
	if err != nil {
		return err
	}
	query := "UPDATE tasks SET title=?, description=?, status=?, priority=?, server_version=?, updated_at=?, last_modified=?, change_seq=?"
	args := []interface{}{title, description, status, priority, newVer, now, now, seq}
	if dueAt != nil {
		query += ", due_at=?"
		if *dueAt == "" {
			args = append(args, nil)
		} else {
			args = append(args, *dueAt)
		}
	}
	if completedAt != nil {
		query += ", completed_at=?"
		if *completedAt == "" {
			args = append(args, nil)
		} else {
			args = append(args, *completedAt)
		}
	}
	if extra != nil {
		if extra.SortOrder != nil {
			query += ", sort_order=?"
			args = append(args, *extra.SortOrder)
		}
		if extra.RecurrenceType != nil {
			query += ", recurrence_type=?"
			args = append(args, *extra.RecurrenceType)
		}
		if extra.RecurrenceSeriesID != nil {
			query += ", recurrence_series_id=?"
			args = append(args, *extra.RecurrenceSeriesID)
		}
		if extra.Category != nil {
			query += ", category_id=?"
			args = append(args, *extra.Category)
		}
	}
	query += " WHERE id=? AND user_id=?"
	args = append(args, taskID, userID)
	// 乐观锁：oldVer>0 时要求版本匹配；不匹配说明已被他人修改
	if oldVer > 0 {
		query += " AND server_version=?"
		args = append(args, oldVer)
	}

	res, err := q.Exec(query, args...)
	if err != nil {
		return err
	}
	if rows, _ := res.RowsAffected(); rows == 0 && oldVer > 0 {
		return ErrConflict
	}
	return nil
}

// SoftDeleteTaskWithVersion 软删除任务并增加版本号（校验归属；q 传事务以纳入原子提交）
func SoftDeleteTaskWithVersion(q DBTX, userID int, taskID int64, newVer int) error {
	now := time.Now().UTC()
	seq, err := AllocChangeSeq(q, userID)
	if err != nil {
		return err
	}
	_, err = q.Exec(
		"UPDATE tasks SET is_deleted=1, server_version=?, updated_at=?, last_modified=?, change_seq=? WHERE id=? AND user_id=?",
		newVer, now, now, seq, taskID, userID,
	)
	return err
}

// DeriveCompletedAt 按状态迁移推导 completed_at（服务端是唯一事实源，客户端携带的值一律忽略）：
// - 本次状态显式变为 "done"（原非 done）→ 返回当前 UTC 时间戳
// - 本次状态显式变为非 done（原为 done）→ 返回 ""（清除为 NULL）
// - 状态未变、或 done → done → 返回 nil（保持原值）
// hasStatus=false（本次不更新状态）一律保持原值，返回 nil。
func DeriveCompletedAt(oldStatus, newStatus string, hasStatus bool, now time.Time) *string {
	if !hasStatus {
		return nil
	}
	if newStatus == "done" {
		if oldStatus == "done" {
			return nil
		}
		v := now.UTC().Format(time.RFC3339)
		return &v
	}
	if oldStatus == "done" {
		v := ""
		return &v
	}
	return nil
}
