package db

import (
	"fmt"
	"strconv"
	"time"
)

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
