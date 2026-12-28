package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"todoapp/internal/db"
)

// findUserIDByEmail 从 admin 用户列表中查目标用户 id。
func findUserIDByEmail(t *testing.T, email string) int64 {
	t.Helper()
	_, out := doJSON(t, http.MethodGet, "/api/v1/admin/users", adminTok, nil)
	users, _ := dataMap(out)["users"].([]interface{})
	for _, u := range users {
		m, _ := u.(map[string]interface{})
		if m["email"] == email {
			return int64(m["id"].(float64))
		}
	}
	t.Fatalf("未找到用户 %s: %v", email, out)
	return 0
}

// loginWithRefresh 登录并返回 access token 与 refresh cookie。
func loginWithRefresh(t *testing.T, email string) (string, *http.Cookie) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": testPassword})
	resp, err := http.Post(testTS.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		// 同名 cookie 可能多枚（旧路径清除枚在登出时下发）:取非空的有效枚
		if c.Name == "refresh_token" && c.Value != "" {
			cookie = c
		}
	}
	if out.Data.AccessToken == "" || cookie == nil {
		t.Fatalf("登录 %s 应返回 access_token 与 refresh cookie: %d", email, resp.StatusCode)
	}
	return out.Data.AccessToken, cookie
}

// refreshWithCookie 用给定 cookie 调用刷新接口（不依赖 *testing.T，goroutine 安全）。
func refreshWithCookie(cookie *http.Cookie) (int, error) {
	req, _ := http.NewRequest(http.MethodPost, testTS.URL+"/api/v1/auth/refresh", nil)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, nil
}

func TestAdminLockUnlockLoginFlow(t *testing.T) {
	cleanTables(t)
	// 使用独立用户，避免锁定/解锁影响共享账号的后续测试
	if _, err := db.CreateUser("lockflow@test.local", testPassword, "user"); err != nil {
		t.Fatalf("创建锁定流程用户失败: %v", err)
	}
	uid := findUserIDByEmail(t, "lockflow@test.local")

	resp, _ := doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%d/lock", uid), adminTok, map[string]int{"duration_minutes": 30})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("锁定用户应 200, got %d", resp.StatusCode)
	}

	// 锁定期间密码登录应 423
	body, _ := json.Marshal(map[string]string{"email": "lockflow@test.local", "password": testPassword})
	loginResp, err := http.Post(testTS.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusLocked {
		t.Errorf("锁定期间登录应 423, got %d", loginResp.StatusCode)
	}

	resp, _ = doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%d/unlock", uid), adminTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("解锁用户应 200, got %d", resp.StatusCode)
	}

	// 解锁后登录恢复
	loginResp, err = http.Post(testTS.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		t.Errorf("解锁后登录应 200, got %d", loginResp.StatusCode)
	}
}

func TestAdminResetPasswordRevokesRefresh(t *testing.T) {
	cleanTables(t)
	// 使用独立用户，避免重置密码影响共享账号的后续测试
	if _, err := db.CreateUser("resetpw@test.local", testPassword, "user"); err != nil {
		t.Fatalf("创建重置密码用户失败: %v", err)
	}
	uid := findUserIDByEmail(t, "resetpw@test.local")
	oldAccess, cookie := loginWithRefresh(t, "resetpw@test.local")
	// iat 为秒级，等待跨秒避免重置时间与签发时间落在同一秒导致边界歧义
	time.Sleep(1100 * time.Millisecond)

	resp, _ := doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%d/password", uid), adminTok, map[string]string{"new_password": "NewReset@2026x"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("重置密码应 200, got %d", resp.StatusCode)
	}

	// 重置密码后旧 refresh token 应被撤销
	if code, err := refreshWithCookie(cookie); err != nil || code != http.StatusUnauthorized {
		t.Errorf("重置密码后旧 refresh 应失效(401), got %d err=%v", code, err)
	}

	// 重置密码后旧 access token 应立即失效（不能留下最长 15 分钟窗口）
	accessReq, _ := http.NewRequest(http.MethodGet, testTS.URL+"/api/v1/tasks", nil)
	accessReq.Header.Set("Authorization", "Bearer "+oldAccess)
	accessResp, err := http.DefaultClient.Do(accessReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = accessResp.Body.Close()
	if accessResp.StatusCode != http.StatusUnauthorized {
		t.Errorf("重置密码后旧 access token 应失效(401), got %d", accessResp.StatusCode)
	}

	// 新密码可登录
	body, _ := json.Marshal(map[string]string{"email": "resetpw@test.local", "password": "NewReset@2026x"})
	loginResp, err := http.Post(testTS.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		t.Errorf("新密码登录应 200, got %d", loginResp.StatusCode)
	}
}

func TestAdminDeleteUserCascades(t *testing.T) {
	cleanTables(t)
	if _, err := db.CreateUser("cascade@test.local", testPassword, "user"); err != nil {
		t.Fatalf("创建级联测试用户失败: %v", err)
	}
	uid := findUserIDByEmail(t, "cascade@test.local")
	token, cookie := loginWithRefresh(t, "cascade@test.local")
	createTaskViaAPI(t, token, "级联任务")

	resp, _ := doJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/admin/users/%d", uid), adminTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("删除用户应 200, got %d", resp.StatusCode)
	}

	// 旧 refresh token 应被级联清理
	if code, err := refreshWithCookie(cookie); err != nil || code != http.StatusUnauthorized {
		t.Errorf("删除用户后旧 refresh 应失效(401), got %d err=%v", code, err)
	}
	// 该用户的任务数据应被级联清理
	var taskCount int
	if err := db.DB.QueryRow("SELECT COUNT(*) FROM tasks WHERE user_id = ?", uid).Scan(&taskCount); err != nil {
		t.Fatalf("查询级联任务失败: %v", err)
	}
	if taskCount != 0 {
		t.Errorf("删除用户后其任务应被级联清理, 仍剩 %d 条", taskCount)
	}
	var deviceCount int
	if err := db.DB.QueryRow("SELECT COUNT(*) FROM devices WHERE user_id = ?", uid).Scan(&deviceCount); err != nil {
		t.Fatalf("查询级联设备失败: %v", err)
	}
	if deviceCount != 0 {
		t.Errorf("删除用户后其设备应被级联清理, 仍剩 %d 台", deviceCount)
	}
	// 用户已删除：原密码登录失败
	body, _ := json.Marshal(map[string]string{"email": "cascade@test.local", "password": testPassword})
	loginResp, err := http.Post(testTS.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusUnauthorized {
		t.Errorf("已删除用户登录应 401, got %d", loginResp.StatusCode)
	}
	// 该用户任务应被清理（admin 全局任务视角不存在；用 tasks 表无用户归属校验代替：
	// 直接验证 admin 用户列表不再包含该用户）
	_, out := doJSON(t, http.MethodGet, "/api/v1/admin/users", adminTok, nil)
	for _, u := range dataMap(out)["users"].([]interface{}) {
		if m, _ := u.(map[string]interface{}); m["email"] == "cascade@test.local" {
			t.Errorf("删除后用户列表不应包含该用户: %v", out)
		}
	}
}

func TestAdminDeleteLastAdminRejected(t *testing.T) {
	cleanTables(t)
	adminUID := findUserIDByEmail(t, "admin@test.local")
	resp, _ := doJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/admin/users/%d", adminUID), adminTok, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("删除最后一个管理员应 400, got %d", resp.StatusCode)
	}
}

// TestAdminUpdateLastAdminRejected 回归：最后一名管理员禁止降级。
// 历史实现 UpdateUser 无 adminCount 检查，把唯一 admin 降为 user 后系统失去管理入口
// （删除路径有保护，更新路径遗漏，属已知遗漏缺陷）
// firstAdminID 从 users 表按角色取管理员 id（不走脱敏后的列表接口）
func firstAdminID(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := db.DB.QueryRow("SELECT id FROM users WHERE role = 'admin' ORDER BY id LIMIT 1").Scan(&id); err != nil {
		t.Fatalf("查询管理员失败: %v", err)
	}
	return id
}

func TestAdminUpdateLastAdminRejected(t *testing.T) {
	cleanTables(t)
	adminUID := firstAdminID(t)
	resp, _ := doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/admin/users/%d", adminUID), adminTok,
		map[string]string{"role": "user"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("降级最后一个管理员应 400, got %d", resp.StatusCode)
	}

	// 角色必须保持 admin：否则后续管理操作全部无法进行
	var role string
	if err := db.DB.QueryRow("SELECT role FROM users WHERE id = ?", adminUID).Scan(&role); err != nil {
		t.Fatalf("查询角色失败: %v", err)
	}
	if role != "admin" {
		t.Errorf("最后一个管理员角色不得被降级, got %q", role)
	}
}

// TestAdminUpdateLastAdminEmailOnly 更新最后一名管理员的邮箱（非角色字段）不受限制
func TestAdminUpdateLastAdminEmailOnly(t *testing.T) {
	cleanTables(t)
	adminUID := firstAdminID(t)
	t.Cleanup(func() {
		_, _ = db.DB.Exec("UPDATE users SET email = 'admin@test.local' WHERE id = ?", adminUID)
	})
	resp, out := doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/admin/users/%d", adminUID), adminTok,
		map[string]string{"email": "admin.renamed@test.local"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("仅更新邮箱应 200, got %d %v", resp.StatusCode, out)
	}
	var role string
	if err := db.DB.QueryRow("SELECT role FROM users WHERE id = ?", adminUID).Scan(&role); err != nil {
		t.Fatalf("查询角色失败: %v", err)
	}
	if role != "admin" {
		t.Errorf("更新邮箱不得影响角色, got %q", role)
	}
}

// TestAdminUpdateUserDemotionAllowedWhenOtherAdminsExist 有多名管理员时允许降级
func TestAdminUpdateUserDemotionAllowedWhenOtherAdminsExist(t *testing.T) {
	cleanTables(t)
	if _, err := db.CreateUser("admin2@test.local", testPassword, "admin"); err != nil {
		t.Fatalf("创建第二名管理员失败: %v", err)
	}
	// 测试结束即清理 admin2，避免污染后续用例（如"锁定非最后一名管理员"会创建同名账户）
	t.Cleanup(func() {
		_, _ = db.DB.Exec("DELETE FROM users WHERE email = 'admin2@test.local'")
	})
	var secondAdminUID int64
	if err := db.DB.QueryRow("SELECT id FROM users WHERE email = 'admin2@test.local'").Scan(&secondAdminUID); err != nil {
		t.Fatalf("查询第二名管理员失败: %v", err)
	}
	resp, _ := doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/admin/users/%d", secondAdminUID), adminTok,
		map[string]string{"role": "user"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("存在其他管理员时应允许降级, got %d", resp.StatusCode)
	}
	role, err := db.GetUserRole(fmt.Sprintf("%d", secondAdminUID))
	if err != nil {
		t.Fatalf("查询角色失败: %v", err)
	}
	if role != "user" {
		t.Errorf("降级后角色应为 user, got %q", role)
	}
}

func TestAdminDeleteNonexistentUser(t *testing.T) {
	cleanTables(t)
	resp, _ := doJSON(t, http.MethodDelete, "/api/v1/admin/users/999999", adminTok, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("删除不存在用户应 404, got %d", resp.StatusCode)
	}
}

func TestAdminResetPasswordNonexistentUser(t *testing.T) {
	cleanTables(t)
	resp, _ := doJSON(t, http.MethodPost, "/api/v1/admin/users/999999/reset_password", adminTok,
		map[string]interface{}{"new_password": testPassword})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("重置不存在用户的密码应 404（不得谎报重置成功）, got %d", resp.StatusCode)
	}
}

func TestAdminLockSelfDenied(t *testing.T) {
	cleanTables(t)
	id := userIDByEmail(t, "admin@test.local")
	resp, out := doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%d/lock", id), adminTok,
		map[string]interface{}{"duration_minutes": 30})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("锁定当前管理员账户应被拒绝: %d %v", resp.StatusCode, out)
	}
	var locked string
	if err := db.DB.QueryRow("SELECT COALESCE(locked_until, '') FROM users WHERE id = ?", id).Scan(&locked); err != nil || locked != "" {
		t.Fatalf("自锁不应生效: locked_until=%q err=%v", locked, err)
	}
}

func TestAdminLockOtherAdminAllowedWhenNotLast(t *testing.T) {
	cleanTables(t)
	// 创建第二名管理员：此时锁定首个管理员不应被"最后一名管理员"保护拦截
	resp, out := doJSON(t, http.MethodPost, "/api/v1/admin/users", adminTok,
		map[string]string{"email": "admin2@test.local", "password": testPassword, "role": "admin"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("创建 admin2 失败: %d %v", resp.StatusCode, out)
	}
	// 无论断言在哪一步失败都直接经 DB 清理 admin2（不依赖 admin 列表 API，避免被锁状态影响）
	t.Cleanup(func() {
		_, _ = db.DB.Exec("DELETE FROM users WHERE email = 'admin2@test.local'")
	})
	admin2Tok := mustLogin("admin2@test.local")
	targetID := userIDByEmail(t, "admin@test.local")

	resp, out = doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%d/lock", targetID), admin2Tok,
		map[string]interface{}{"duration_minutes": 10})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("锁定非最后一名管理员应成功: %d %v", resp.StatusCode, out)
	}

	// 恢复现场：admin 已被锁，必须用未锁定的 admin2 令牌解锁（adminTok 属被锁者，可能失效）
	unlockResp, unlockOut := doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%d/unlock", targetID), admin2Tok, nil)
	if unlockResp.StatusCode != http.StatusOK {
		t.Fatalf("解锁目标管理员失败: %d %v", unlockResp.StatusCode, unlockOut)
	}
}
