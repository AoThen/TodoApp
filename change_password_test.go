package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"todoapp/internal/db"
)

// doChangePassword 调用自助改密端点并解析信封
func doChangePassword(t *testing.T, token, oldPassword, newPassword string) changePasswordResult {
	t.Helper()
	body, _ := json.Marshal(map[string]string{
		"old_password": oldPassword,
		"new_password": newPassword,
	})
	req, err := http.NewRequest(http.MethodPost, testTS.URL+"/api/v1/users/me/password", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Data map[string]interface{} `json:"data"`
		Err  string                 `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return changePasswordResult{StatusCode: resp.StatusCode, Data: out.Data, Err: out.Err}
}

// changePasswordResult 改密端点解析结果
type changePasswordResult struct {
	StatusCode int
	Data       map[string]interface{}
	Err        string
}

// getMeWithStatus 用指定令牌访问 /users/me，返回状态码与响应体
func getMeWithStatus(t *testing.T, token string) (int, map[string]interface{}) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, testTS.URL+"/api/v1/users/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Data map[string]interface{} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out.Data
}

// loginMustChangeFlag 登录并返回响应中的 must_change_password 布尔值
func loginMustChangeFlag(t *testing.T, email string) bool {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": testPassword})
	req, err := http.NewRequest(http.MethodPost, testTS.URL+"/api/v1/auth/login", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("登录 %s 失败: %d", email, resp.StatusCode)
	}
	var out struct {
		Data map[string]interface{} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	flag, _ := out.Data["must_change_password"].(bool)
	return flag
}

func TestChangePasswordSuccess(t *testing.T) {
	cleanTables(t)
	email := "chpw-success@example.com"
	if _, err := db.CreateUser(email, testPassword, "user"); err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	oldTok, refreshCookie := loginWithRefresh(t, email)

	got := doChangePassword(t, oldTok, testPassword, "NewPassw0rd!@#")
	if got.StatusCode != http.StatusOK {
		t.Fatalf("改密应成功，得到 %d: %s", got.StatusCode, got.Err)
	}
	newTok, _ := got.Data["access_token"].(string)
	if newTok == "" {
		t.Fatal("改密响应缺少 access_token")
	}
	if flag, _ := got.Data["must_change_password"].(bool); flag {
		t.Error("改密成功后 must_change_password 应为 false")
	}

	// 旧访问令牌因凭证水位抬升立即失效，新令牌可用
	if code, _ := getMeWithStatus(t, oldTok); code != http.StatusUnauthorized {
		t.Errorf("旧令牌应 401，得到 %d", code)
	}
	if code, _ := getMeWithStatus(t, newTok); code != http.StatusOK {
		t.Errorf("新令牌应可用，得到 %d", code)
	}

	// 旧刷新令牌已被撤销：携带旧 cookie 刷新应 401
	refreshReq, _ := http.NewRequest(http.MethodPost, testTS.URL+"/api/v1/auth/refresh", nil)
	refreshReq.Header.Set("Content-Type", "application/json")
	refreshReq.AddCookie(refreshCookie)
	refreshResp, err := http.DefaultClient.Do(refreshReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = refreshResp.Body.Close() }()
	if refreshResp.StatusCode != http.StatusUnauthorized {
		t.Errorf("旧刷新令牌应 401，得到 %d", refreshResp.StatusCode)
	}

	// 新密码可正常登录
	if code := respCodeForPasswordLogin(t, email, "NewPassw0rd!@#"); code != http.StatusOK {
		t.Errorf("新密码登录应成功，得到 %d", code)
	}
}

// respCodeForPasswordLogin 以指定密码登录，返回状态码
func respCodeForPasswordLogin(t *testing.T, email, password string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	req, err := http.NewRequest(http.MethodPost, testTS.URL+"/api/v1/auth/login", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

func TestChangePasswordWrongOldPassword(t *testing.T) {
	cleanTables(t)
	email := "chpw-wrong@example.com"
	if _, err := db.CreateUser(email, testPassword, "user"); err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	tok := mustLogin(email)

	got := doChangePassword(t, tok, "not-the-old-password", "NewPassw0rd!@#")
	if got.StatusCode != http.StatusBadRequest {
		t.Fatalf("旧密码错误应 400，得到 %d: %s", got.StatusCode, got.Err)
	}
	count, err := db.GetFailedAttemptsCount(email)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("失败计数应为 1（与登录共享），得到 %d", count)
	}
}

func TestChangePasswordSameAsOld(t *testing.T) {
	cleanTables(t)
	email := "chpw-same@example.com"
	if _, err := db.CreateUser(email, testPassword, "user"); err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	tok := mustLogin(email)

	got := doChangePassword(t, tok, testPassword, testPassword)
	if got.StatusCode != http.StatusBadRequest {
		t.Fatalf("新密码与旧密码相同应 400，得到 %d: %s", got.StatusCode, got.Err)
	}
}

func TestChangePasswordWeakNewPassword(t *testing.T) {
	cleanTables(t)
	email := "chpw-weak@example.com"
	if _, err := db.CreateUser(email, testPassword, "user"); err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	tok := mustLogin(email)

	got := doChangePassword(t, tok, testPassword, "weak")
	if got.StatusCode != http.StatusBadRequest {
		t.Fatalf("弱密码应 400，得到 %d: %s", got.StatusCode, got.Err)
	}
}

func TestChangePasswordConsumesMustChangeFlag(t *testing.T) {
	cleanTables(t)
	email := "chpw-flag@example.com"
	if _, err := db.CreateUser(email, testPassword, "user"); err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	if _, err := db.DB.Exec("UPDATE users SET must_change_password = 1 WHERE email = ?", email); err != nil {
		t.Fatal(err)
	}
	tok := mustLogin(email)

	if !loginMustChangeFlag(t, email) {
		t.Error("置位后登录响应应携带 must_change_password=true")
	}
	if code, meData := getMeWithStatus(t, tok); code != http.StatusOK {
		t.Fatalf("测试令牌应可用，得到 %d", code)
	} else if flag, _ := meData["must_change_password"].(bool); !flag {
		t.Error("/users/me 应返回 must_change_password=true")
	}

	got := doChangePassword(t, tok, testPassword, "NewPassw0rd!@#")
	if got.StatusCode != http.StatusOK {
		t.Fatalf("改密应成功，得到 %d: %s", got.StatusCode, got.Err)
	}
	// 新密码登录：标记应已清零
	if loginFlagWithPassword(t, email, "NewPassw0rd!@#") {
		t.Error("改密成功后登录不应再携带 must_change_password")
	}
}

// loginFlagWithPassword 以指定密码登录并返回 must_change_password 标记
func loginFlagWithPassword(t *testing.T, email, password string) bool {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	req, err := http.NewRequest(http.MethodPost, testTS.URL+"/api/v1/auth/login", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("以新密码登录 %s 失败: %d", email, resp.StatusCode)
	}
	var out struct {
		Data map[string]interface{} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	flag, _ := out.Data["must_change_password"].(bool)
	return flag
}

func TestChangePasswordLockedAccount(t *testing.T) {
	cleanTables(t)
	email := "chpw-locked@example.com"
	if _, err := db.CreateUser(email, testPassword, "user"); err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	tok := mustLogin(email)
	if _, err := db.DB.Exec(
		"UPDATE users SET locked_until = datetime('now', '+30 minutes') WHERE email = ?", email); err != nil {
		t.Fatal(err)
	}

	// 锁定经 CheckAccess 全端点生效：锁定后旧访问令牌即失效，
	// 请求在中间件层被 401 拦截（handler 内 423 预检为纵深防御，正常不可达）
	got := doChangePassword(t, tok, testPassword, "NewPassw0rd!@#")
	if got.StatusCode != http.StatusUnauthorized {
		t.Fatalf("锁定账户的改密请求应被拦截，得到 %d: %s", got.StatusCode, got.Err)
	}
	if code := respCodeForPasswordLogin(t, email, testPassword); code != http.StatusLocked {
		t.Errorf("锁定期间登录应 423，得到 %d", code)
	}
}
