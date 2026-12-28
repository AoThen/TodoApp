package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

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
// 不变量：`change_seq > cursor` 分页正确性依赖每任务 seq 唯一——若多条任务共享同一
// seq 且恰好跨页边界，同 seq 的尾部条目会被续拉游标跳过而漏拉。因此任何批量写路径
// （批量删除/导入/删分类归零等）必须逐任务调用 AllocChangeSeq（P0 教训，回归见
// TestBatchOpsAllocateIndependentChangeSeq、TestCategoryDeleteReassignsTasks）。
func GetTasksChangedSinceSeq(q DBTX, userID int, sinceSeq int64) ([]map[string]interface{}, int64, bool, error) {
	// 注意：必须携带 due_at/created_at/completed_at，否则对端（安卓增量拉取）会丢失
	// 截止时间与完成时间——服务端生成的循环任务下一次 occurrence 也会因此缺 due_at
	rows, err := q.Query(`
		SELECT id, COALESCE(local_id,''), server_version, title, COALESCE(description,''),
		       status, COALESCE(priority,'medium'), is_deleted, updated_at, last_modified,
		       COALESCE(due_at,''), COALESCE(created_at,''), COALESCE(completed_at,''),
		       COALESCE(sort_order,0), COALESCE(recurrence_type,''), COALESCE(recurrence_series_id,''),
		       COALESCE(category_id,0),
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
		var categoryID int64
		var changeSeq int64
		if err := rows.Scan(&id, &localID, &serverVersion, &title, &description, &status, &priority,
			&isDeleted, &updatedAt, &lastModified, &dueAt, &createdAt, &completedAt,
			&sortOrder, &recurrenceType, &recurrenceSeriesID, &categoryID, &changeSeq); err != nil {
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
			"category_id":          categoryID,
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

// GetTasksStreaming 流式获取任务（用于大规模导出）
// keyset 分页（created_at, id 复合游标）：并发插入/删除不影响游标稳定性，
// 且免掉 OFFSET 深翻页的 O(n²) 扫描；同刻 created_at 以自增 id 决胜，顺序确定
func GetTasksStreaming(userID int, batchSize int, processFunc func([]map[string]interface{}) error) error {
	var cursorCreatedAt string
	var cursorID int64
	haveCursor := false

	for {
		where := "WHERE user_id = ? AND is_deleted = 0"
		args := []interface{}{userID}
		if haveCursor {
			// COALESCE 归一 NULL 创建时间为空串，与扫描展示值（NULL→""）一致
			where += " AND (COALESCE(created_at,'') < ? OR (COALESCE(created_at,'') = ? AND id < ?))"
			args = append(args, cursorCreatedAt, cursorCreatedAt, cursorID)
		}
		query := `
				SELECT id, local_id, server_version, title, description, status, priority,
				       due_at, created_at, updated_at, completed_at, is_deleted, last_modified,
				       COALESCE(sort_order,0) sort_order, COALESCE(recurrence_type,'') recurrence_type,
				       COALESCE(recurrence_series_id,'') recurrence_series_id, COALESCE(category_id,0) category_id
				FROM tasks
				` + where + `
				ORDER BY COALESCE(created_at,'') DESC, id DESC
				LIMIT ?
			`
		args = append(args, batchSize)
		rows, err := DB.Query(query, args...)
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
			var categoryID int64
			if err := rows.Scan(&id, &localID, &serverVersion, &title, &description, &status, &priority, &dueAt, &createdAt, &updatedAt, &completedAt, &isDeleted, &lastModified,
				&sortOrderVal, &recurrenceType, &recurrenceSeriesID, &categoryID); err != nil {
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
				"category_id":          categoryID,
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

		// 推进复合游标：本批最后一行（created_at, id）
		cursorCreatedAt, _ = batch[len(batch)-1]["created_at"].(string)
		cursorID, _ = batch[len(batch)-1]["id"].(int64)
		haveCursor = true
		if len(batch) < batchSize {
			break
		}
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

// GetTasksFiltered 分页过滤查询。category 取值：空/"all" = 全部；"0" = 未分类；
// 数字 = 该分类；非数字 = 保证无命中（与非法 status/priority 过滤的空结果语义一致）
func GetTasksFiltered(userID int, page, pageSize int, status, priority, category, search, sortBy, sortOrder string) ([]map[string]interface{}, int, error) {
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
	if category != "" && category != "all" {
		if catID, err := strconv.Atoi(category); err == nil {
			whereClause += " AND category_id = ?"
			args = append(args, catID)
		} else {
			// 非数字分类值保证无命中（category_id >= 0），避免 SQLite 列亲和性的隐式类型转换陷阱
			whereClause += " AND category_id = -1"
		}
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
			COALESCE(sort_order,0) sort_order, COALESCE(recurrence_type,'') recurrence_type,
			COALESCE(recurrence_series_id,'') recurrence_series_id, COALESCE(category_id,0) category_id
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
		var categoryID int64

		if err := rows.Scan(&id, &localID, &serverVersion, &title, &description, &statusVal, &priorityVal,
			&dueAt, &createdAt, &updatedAt, &completedAt, &isDeleted, &lastModified,
			&sortOrderVal, &recurrenceType, &recurrenceSeriesID, &categoryID); err != nil {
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
			"category_id":          categoryID,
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
	var categoryID int64

	err := DB.QueryRow(`
		SELECT id, local_id, server_version, title, description, status, priority, 
		       due_at, created_at, updated_at, completed_at, is_deleted, last_modified,
		       sort_order, recurrence_type, recurrence_series_id, COALESCE(category_id,0)
		FROM tasks 
		WHERE id = ? AND user_id = ?
	`, taskID, userID).Scan(&id, &localID, &serverVersion, &title, &description,
		&status, &priority, &dueAt, &createdAt, &updatedAt, &completedAt, &isDeleted, &lastModified,
		&sortOrderVal, &recurrenceType, &recurrenceSeriesID, &categoryID)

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
		"category_id":          categoryID,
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
// status/priority 为空时补默认值，dueAt 为空时写入 NULL，categoryID 为 0 表示未分类
func CreateTaskFull(userID int, localID, title, description, status, priority, dueAt string, categoryID int64) (int64, error) {
	if status == "" {
		status = "todo"
	}
	if priority == "" {
		priority = "medium"
	}
	if categoryID < 0 {
		categoryID = 0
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
		INSERT INTO tasks (user_id, local_id, server_version, title, description, status, priority, due_at, is_deleted, created_at, updated_at, last_modified, completed_at, category_id, change_seq)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?)
	`, userID, localID, 1, title, description, status, priority, due, now, now, now, completedAt, categoryID, seq)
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
		if extra.Category != nil {
			// 显式携带才更新（0 = 归未分类）；缺省保持原值
			query += "category_id = ?, "
			args = append(args, *extra.Category)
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
	// （循环任务"完成时物化下一次"的迁移判断也以此为基准，同事务内 TOCTOU 安全）
	oldTaskStatus := ""
	if status != "" {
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
	// 循环任务衍生处理与本次更新同事务（与 sync 通道 afterTaskUpdate 口径一致）：
	// 旧状态基准在写锁后读取，"完成时物化下一次"不再受事务外并发写干扰
	if extra != nil && extra.RecurrenceType != nil && IsValidRecurrenceRule(*extra.RecurrenceType) {
		if _, err := EnsureRecurrenceSeriesID(tx, userID, taskID); err != nil {
			return err
		}
	}
	if status == "done" && oldTaskStatus != "" && oldTaskStatus != "done" {
		if err := MaterializeNextTx(tx, userID, taskID); err != nil {
			return err
		}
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
	var categoryID int64
	err = tx.QueryRow(
		"SELECT COALESCE(local_id,''), server_version, title, COALESCE(description,''), status, COALESCE(priority,'medium'), COALESCE(due_at,''), COALESCE(created_at,''), COALESCE(category_id,0) FROM tasks WHERE id = ?",
		taskID,
	).Scan(&localID, &serverVersion, &title, &description, &status, &priority, &dueAt, &createdAt, &categoryID)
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
		"category_id":    categoryID,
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
