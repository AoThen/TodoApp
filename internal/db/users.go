package db

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/bcrypt"
)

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
		return 0, ErrEmailExists
	}

	// 验证角色
	if role != "admin" && role != "user" {
		return 0, ErrInvalidRole
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC()
	tx, err := DB.Begin()
	if err != nil {
		return 0, err
	}
	result, err := tx.Exec(
		"INSERT INTO users (email, password_hash, role, must_change_password, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
		email, string(hash), role, role == "admin", now, now,
	)
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	// 新用户随创建装默认分类（工作/生活/其他）；与用户行同事务，失败不留下无分类用户
	userID, err := result.LastInsertId()
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	if err := SeedDefaultCategories(tx, int(userID)); err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}

	return userID, nil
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

	// 最后一名管理员禁止降级（与 DeleteUser 的保护对称：删除路径已有 adminCount<=1 检查）。
	// 先写后读：deferred 事务首个写语句才拿写锁，并发降级在写锁后重验，两个并发无法双双通过
	if role == "user" && oldRole == "admin" {
		if _, err = tx.Exec("UPDATE users SET updated_at = updated_at WHERE id = ?", userID); err != nil {
			return err
		}
		var adminCount int
		if err = tx.QueryRow("SELECT COUNT(*) FROM users WHERE role = 'admin'").Scan(&adminCount); err != nil {
			return err
		}
		if adminCount <= 1 {
			return fmt.Errorf("无法降级系统中最后一个管理员: %w", ErrLastAdmin)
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
	res, err := tx.Exec("UPDATE users SET password_hash = ?, must_change_password = ?, token_valid_before = ?, updated_at = ? WHERE id = ?",
		string(hash), true, now, now, userID)
	if err != nil {
		return err
	}
	// 用户不存在（如并发删除）：不落"重置成功"，按无匹配行回报，与 ChangeOwnPassword 的 CAS 口径一致（defer 回滚事务）
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

var (
	// ErrEmailExists 邮箱已被注册
	ErrEmailExists = errors.New("邮箱已被注册")
	// ErrInvalidRole 用户角色非法
	ErrInvalidRole = errors.New("无效的角色")
	// ErrLastAdmin 系统中不存在其他有效管理员，最后一名管理员保护生效
	// （删除/降级/锁定均被拒绝）；handler 经 errors.Is 匹配后按路径回 400 业务消息
	ErrLastAdmin = errors.New("系统中最后一个管理员")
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

// LockUserAccount 锁定用户账户；最后一名的有效管理员保护在写锁内重验，
// 并发解锁/删除改变计数时以锁内状态为准
func LockUserAccount(userID int64, durationMinutes int) error {
	// 锁定时间由 Go 侧计算：SQLite 的 datetime modifier 不支持 %d 字面量，
	// 原实现会把无效 modifier 传入 datetime() 得到 NULL，导致锁定从未生效
	lockedUntil := time.Now().UTC().Add(time.Duration(durationMinutes) * time.Minute)

	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer rollbackOnExit(tx)

	// 先写后读：写锁生效前并发解锁/删除可使"最后一名有效管理员"检查失真
	if _, err = tx.Exec("UPDATE users SET updated_at = updated_at WHERE id = ?", userID); err != nil {
		return err
	}
	var role string
	if err = tx.QueryRow("SELECT role FROM users WHERE id = ?", userID).Scan(&role); err != nil {
		return err
	}
	if role == "admin" {
		var activeAdmins int
		if err = tx.QueryRow("SELECT COUNT(*) FROM users WHERE role = 'admin' AND (locked_until IS NULL OR datetime(locked_until) <= datetime('now'))").Scan(&activeAdmins); err != nil {
			return err
		}
		if activeAdmins <= 1 {
			return fmt.Errorf("无法锁定系统中最后一个管理员: %w", ErrLastAdmin)
		}
	}
	if _, err = tx.Exec(
		"UPDATE users SET locked_until = ?, updated_at = ? WHERE id = ?",
		lockedUntil, time.Now().UTC(), userID,
	); err != nil {
		return err
	}
	return tx.Commit()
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
	var email string
	err := DB.QueryRow("SELECT email FROM users WHERE id = ?", userID).Scan(&email)
	if err != nil {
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

	// 保护检查须在写锁内进行：deferred 事务首个写语句才拿锁，
	// 并发的"删除最后两名管理员"若在锁外各查各的会双双通过，系统失去管理入口
	if _, err = tx.Exec("UPDATE users SET updated_at = updated_at WHERE id = ?", userID); err != nil {
		return err
	}
	var adminCount int
	if err = tx.QueryRow("SELECT COUNT(*) FROM users WHERE role = 'admin'").Scan(&adminCount); err != nil {
		return err
	}
	var isAdmin string
	if err = tx.QueryRow("SELECT role FROM users WHERE id = ?", userID).Scan(&isAdmin); err != nil {
		return err
	}
	if isAdmin == "admin" && adminCount <= 1 {
		return fmt.Errorf("无法删除系统中最后一个管理员: %w", ErrLastAdmin)
	}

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
