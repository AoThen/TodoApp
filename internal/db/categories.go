package db

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mattn/go-sqlite3"
)

// MaxCategories 单用户分类上限：超出拒绝新增，防止滥用
const MaxCategories = 20

// MaxCategoryNameLen 分类名长度上限（去首尾空白后 1~20 字符）
const MaxCategoryNameLen = 20

// CategoryColorPalette 新建分类时按已有数量轮转分配的配色（默认三分类颜色固定，见 DefaultCategories）
var CategoryColorPalette = []string{
	"#3b82f6", "#10b981", "#f59e0b", "#8b5cf6", "#ec4899",
	"#06b6d4", "#ef4444", "#6366f1", "#14b8a6", "#f43f5e",
}

// Category 用户自定义任务分类（工作/生活/其他等）
type Category struct {
	ID        int64
	Name      string
	Color     string
	SortOrder float64
}

// 哨兵错误：handler 层据此映射精确 HTTP 状态码（400/404/409）
var (
	ErrCategoryNameEmpty   = errors.New("分类名称不能为空")
	ErrCategoryNameTooLong = fmt.Errorf("分类名称不能超过 %d 个字符", MaxCategoryNameLen)
	ErrCategoryExists      = errors.New("分类已存在")
	ErrCategoryNotFound    = errors.New("分类不存在")
	ErrCategoryLimit       = fmt.Errorf("分类数量已达上限（%d 个）", MaxCategories)
)

// DefaultCategories 新用户/存量用户补装的默认分类（颜色固定，顺序即 sort_order）
func DefaultCategories() []Category {
	return []Category{
		{Name: "工作", Color: "#3b82f6", SortOrder: 0},
		{Name: "生活", Color: "#10b981", SortOrder: 1},
		{Name: "其他", Color: "#f59e0b", SortOrder: 2},
	}
}

// SeedDefaultCategories 幂等补装默认分类（INSERT OR IGNORE 按 (user_id,name) 唯一键去重）。
// 新用户创建、初始管理员、存量库升级（migrateV3）共用；用户已有的同名分类不受影响
func SeedDefaultCategories(q DBTX, userID int) error {
	now := time.Now().UTC()
	for _, c := range DefaultCategories() {
		if _, err := q.Exec(
			"INSERT OR IGNORE INTO categories (user_id, name, color, sort_order, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
			userID, c.Name, c.Color, c.SortOrder, now, now,
		); err != nil {
			return fmt.Errorf("补装默认分类 %s 失败: %w", c.Name, err)
		}
	}
	return nil
}

// GetCategories 返回用户全部分类（sort_order 创建序；q 可传事务）
func GetCategories(q DBTX, userID int) ([]Category, error) {
	rows, err := q.Query("SELECT id, name, color, sort_order FROM categories WHERE user_id = ? ORDER BY sort_order, id", userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var list []Category
	for rows.Next() {
		var c Category
		if err := rows.Scan(&c.ID, &c.Name, &c.Color, &c.SortOrder); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return list, nil
}

// CategoryExistsForUser 判断分类是否属于该用户。categoryID<=0（未分类）恒有效；
// 归属校验防越权引用他人分类（分类 ID 是用户级自增，跨用户数值会碰撞）
func CategoryExistsForUser(q DBTX, userID int, categoryID int64) (bool, error) {
	if categoryID <= 0 {
		return true, nil
	}
	var n int
	if err := q.QueryRow("SELECT COUNT(*) FROM categories WHERE user_id = ? AND id = ?", userID, categoryID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// validateCategoryName 分类名合法性（去首尾空白、1~20 字符；空与超长分别给出精确错误）
func validateCategoryName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", ErrCategoryNameEmpty
	}
	if utf8.RuneCountInString(name) > MaxCategoryNameLen {
		return "", ErrCategoryNameTooLong
	}
	return name, nil
}

// CreateCategory 新建分类：名称去重、上限校验，颜色由服务端按已有数量轮转分配
func CreateCategory(userID int, name string) (Category, error) {
	name, err := validateCategoryName(name)
	if err != nil {
		return Category{}, err
	}
	tx, err := DB.Begin()
	if err != nil {
		return Category{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	var count int
	if err := tx.QueryRow("SELECT COUNT(*) FROM categories WHERE user_id = ?", userID).Scan(&count); err != nil {
		return Category{}, err
	}
	if count >= MaxCategories {
		return Category{}, ErrCategoryLimit
	}
	var dup int
	if err := tx.QueryRow("SELECT COUNT(*) FROM categories WHERE user_id = ? AND name = ?", userID, name).Scan(&dup); err != nil {
		return Category{}, err
	}
	if dup > 0 {
		return Category{}, ErrCategoryExists
	}
	color := CategoryColorPalette[count%len(CategoryColorPalette)]
	now := time.Now().UTC()
	// ON CONFLICT 兜底并发竞态：两请求同时通过 dup 检查时，后到者命中 UNIQUE(user_id,name)
	// 静默不插入，以 RowsAffected 判重名（避免把约束错误当成 500）
	res, err := tx.Exec(
		"INSERT INTO categories (user_id, name, color, sort_order, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(user_id, name) DO NOTHING",
		userID, name, color, float64(count), now, now,
	)
	if err != nil {
		return Category{}, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return Category{}, ErrCategoryExists
	}
	if err := tx.Commit(); err != nil {
		return Category{}, err
	}
	committed = true
	id, err := res.LastInsertId()
	if err != nil {
		return Category{}, err
	}
	return Category{ID: id, Name: name, Color: color, SortOrder: float64(count)}, nil
}

// RenameCategory 更名：先校验分类归属（404），再查重名（不含自身），同步 updated_at
func RenameCategory(userID int, categoryID int64, name string) (Category, error) {
	name, err := validateCategoryName(name)
	if err != nil {
		return Category{}, err
	}
	tx, err := DB.Begin()
	if err != nil {
		return Category{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	var owned int
	if err := tx.QueryRow(
		"SELECT COUNT(*) FROM categories WHERE user_id = ? AND id = ?", userID, categoryID,
	).Scan(&owned); err != nil {
		return Category{}, err
	}
	if owned == 0 {
		return Category{}, ErrCategoryNotFound
	}
	var dup int
	if err := tx.QueryRow(
		"SELECT COUNT(*) FROM categories WHERE user_id = ? AND name = ? AND id != ?", userID, name, categoryID,
	).Scan(&dup); err != nil {
		return Category{}, err
	}
	if dup > 0 {
		return Category{}, ErrCategoryExists
	}
	now := time.Now().UTC()
	res, err := tx.Exec(
		"UPDATE categories SET name = ?, updated_at = ? WHERE id = ? AND user_id = ?",
		name, now, categoryID, userID,
	)
	if err != nil {
		// 并发竞态兜底：dup 检查通过后另一请求已抢占同名，UPDATE 命中 UNIQUE 约束
		var sqliteErr *sqlite3.Error
		if errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrConstraint {
			return Category{}, ErrCategoryExists
		}
		return Category{}, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return Category{}, ErrCategoryNotFound
	}
	if err := tx.Commit(); err != nil {
		return Category{}, err
	}
	committed = true
	var c Category
	if err := DB.QueryRow("SELECT id, name, color, sort_order FROM categories WHERE id = ? AND user_id = ?", categoryID, userID).Scan(&c.ID, &c.Name, &c.Color, &c.SortOrder); err != nil {
		return Category{}, err
	}
	return c, nil
}

// DeleteCategory 删除分类，其下任务统一归"未分类"（category_id=0）：
// 逐任务分配独立变更序列后批量置零（与批量删除任务同语义——多任务共享序列会在
// 分页拉取 change_seq > cursor 的页边界被跳过），随后删除分类行。
// 不递增 server_version：这是服务端批量修正而非用户编辑，递增会造成各设备
// 未决 delta 与旧版本失配、反复虚假冲突。返回被归零的任务数
func DeleteCategory(userID int, categoryID int64) (int, error) {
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
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM categories WHERE user_id = ? AND id = ?", userID, categoryID).Scan(&n); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, ErrCategoryNotFound
	}
	// 软删任务的 category_id 保持悬空（客户端渲染兜底为未分类），不浪费变更序列
	var taskIDs []int64
	rows, err := tx.Query("SELECT id FROM tasks WHERE user_id = ? AND category_id = ? AND is_deleted = 0", userID, categoryID)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		taskIDs = append(taskIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	for _, taskID := range taskIDs {
		seq, err := AllocChangeSeq(tx, userID)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(
			"UPDATE tasks SET category_id = 0, change_seq = ? WHERE id = ? AND user_id = ?",
			seq, taskID, userID,
		); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec("DELETE FROM categories WHERE user_id = ? AND id = ?", userID, categoryID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	committed = true
	return len(taskIDs), nil
}
