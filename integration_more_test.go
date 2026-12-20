package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"todoapp/internal/db"
)

// ---------------- 通知 ----------------

func createNotificationViaAPI(t *testing.T, token, title string) map[string]interface{} {
	t.Helper()
	resp, out := doJSON(t, http.MethodPost, "/api/v1/notifications", token, map[string]string{
		"type": "system", "title": title, "content": "通知内容 " + title, "priority": "normal",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("创建通知失败: %d %v", resp.StatusCode, out)
	}
	return dataMap(out)
}

func TestNotificationLifecycle(t *testing.T) {
	cleanTables(t)
	n1 := createNotificationViaAPI(t, userTok, "通知A")
	n2 := createNotificationViaAPI(t, userTok, "通知B")
	n1ID := int(n1["id"].(float64))

	// 列表
	resp, out := doJSON(t, http.MethodGet, "/api/v1/notifications", userTok, nil)
	data := dataMap(out)
	list, _ := data["notifications"].([]interface{})
	if resp.StatusCode != http.StatusOK || len(list) != 2 {
		t.Errorf("通知列表应 2 条: %d %v", resp.StatusCode, data)
	}

	// 未读数
	_, out = doJSON(t, http.MethodGet, "/api/v1/notifications/unread-count", userTok, nil)
	if resp.StatusCode != http.StatusOK || dataMap(out)["unread_count"].(float64) != 2 {
		t.Errorf("未读数应为 2: %d %v", resp.StatusCode, out)
	}

	// 标记单条已读
	resp, out = doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/notifications/%d/read", n1ID), userTok, nil)
	if resp.StatusCode != http.StatusOK || dataMap(out)["status"] != "已标记为已读" {
		t.Errorf("标记已读失败: %d %v", resp.StatusCode, out)
	}
	_, out = doJSON(t, http.MethodGet, "/api/v1/notifications/unread-count", userTok, nil)
	if dataMap(out)["unread_count"].(float64) != 1 {
		t.Errorf("标记后未读数应为 1: %v", out)
	}

	// 全部已读
	resp, _ = doJSON(t, http.MethodPatch, "/api/v1/notifications/read-all", userTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("全部已读应 200, got %d", resp.StatusCode)
	}
	_, out = doJSON(t, http.MethodGet, "/api/v1/notifications/unread-count", userTok, nil)
	if dataMap(out)["unread_count"].(float64) != 0 {
		t.Errorf("全部已读后未读数应为 0: %v", out)
	}

	// 删除
	resp, out = doJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/notifications/%d", int(n2["id"].(float64))), userTok, nil)
	if resp.StatusCode != http.StatusOK || dataMap(out)["status"] != "已删除" {
		t.Errorf("删除通知失败: %d %v", resp.StatusCode, out)
	}

	// 用户隔离：B 看不到 A 的通知
	resp, out = doJSON(t, http.MethodGet, "/api/v1/notifications", user2Tok, nil)
	if list, _ := dataMap(out)["notifications"].([]interface{}); resp.StatusCode != http.StatusOK || len(list) != 0 {
		t.Errorf("用户 B 不应看到 A 的通知: %v", out)
	}
}

func TestCreateNotificationValidation(t *testing.T) {
	cleanTables(t)
	resp, _ := doJSON(t, http.MethodPost, "/api/v1/notifications", userTok, map[string]string{"type": "system"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("缺标题/内容应 400, got %d", resp.StatusCode)
	}
}

// ---------------- 数据导出与导入 ----------------

func TestExportJSON(t *testing.T) {
	cleanTables(t)
	createTaskViaAPI(t, userTok, "导出任务1")
	createTaskViaAPI(t, userTok, "导出任务2")

	req, _ := http.NewRequest(http.MethodGet, testTS.URL+"/api/v1/export?type=tasks&format=json", nil)
	req.Header.Set("Authorization", "Bearer "+userTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("导出应 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("JSON 导出 Content-Type 错误: %q", ct)
	}
	var tasks []map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&tasks); err != nil {
		t.Fatalf("导出 JSON 解析失败: %v", err)
	}
	if len(tasks) != 2 {
		t.Errorf("导出应含 2 个任务, got %d", len(tasks))
	}
}

func TestExportCSV(t *testing.T) {
	cleanTables(t)
	createTaskViaAPI(t, userTok, "CSV任务")

	req, _ := http.NewRequest(http.MethodGet, testTS.URL+"/api/v1/export?type=tasks&format=csv", nil)
	req.Header.Set("Authorization", "Bearer "+userTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CSV 导出应 200, got %d", resp.StatusCode)
	}
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	if !bytes.Contains(buf.Bytes(), []byte("id,local_id,server_version,title")) {
		t.Errorf("CSV 导出缺少表头: %q", buf.String())
	}
	if !bytes.Contains(buf.Bytes(), []byte("CSV任务")) {
		t.Errorf("CSV 导出缺少任务数据: %q", buf.String())
	}
}

// failAfterWriter 在第 failAt 次 Write 起返回错误，模拟导出中途写失败
type failAfterWriter struct {
	header http.Header
	body   bytes.Buffer
	calls  int
	failAt int
}

func (w *failAfterWriter) Header() http.Header         { return w.header }
func (w *failAfterWriter) WriteHeader(int)             {}
func (w *failAfterWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls >= w.failAt {
		return 0, errors.New("模拟写失败")
	}
	return w.body.Write(p)
}

func exportRequestFor(t *testing.T, format string) *http.Request {
	t.Helper()
	var uid int
	if err := db.DB.QueryRow("SELECT id FROM users WHERE email = ?", "user@test.local").Scan(&uid); err != nil {
		t.Fatalf("查询测试用户失败: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/export?type=tasks&format="+format, nil)
	return req.WithContext(context.WithValue(req.Context(), ctxKeyUserID, strconv.Itoa(uid)))
}

// 导出写流中途失败：响应头已发出后不得再追加 ErrorResponse 的 JSON 状态行，
// 只记日志中止流（回归用例：防 500 行拼进响应体损坏导出文件）
func TestExportJSONMidStreamFailure(t *testing.T) {
	cleanTables(t)
	createTaskViaAPI(t, userTok, "流故障任务")

	w := &failAfterWriter{header: http.Header{}, failAt: 2}
	handleExport(w, exportRequestFor(t, "json"))
	if bytes.Contains(w.body.Bytes(), []byte(`"error"`)) {
		t.Errorf("中途失败不应把错误 JSON 拼进导出体: %q", w.body.String())
	}
}

func TestExportCSVMidStreamFailure(t *testing.T) {
	cleanTables(t)
	createTaskViaAPI(t, userTok, "流故障任务")

	// 第 1 次 Write 为 BOM、第 2 次为表头行：表头写入失败同样不得追加错误响应
	w := &failAfterWriter{header: http.Header{}, failAt: 2}
	handleExport(w, exportRequestFor(t, "csv"))
	if bytes.Contains(w.body.Bytes(), []byte(`"error"`)) {
		t.Errorf("表头写失败不应把错误 JSON 拼进导出体: %q", w.body.String())
	}
}

func TestExportInvalidType(t *testing.T) {
	cleanTables(t)
	resp, _ := doJSON(t, http.MethodGet, "/api/v1/export?type=users&format=json", userTok, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("非法导出类型应 400, got %d", resp.StatusCode)
	}
}

func importFile(t *testing.T, token, filename, content, format string) (*http.Response, map[string]interface{}) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", filename)
	_, _ = fw.Write([]byte(content))
	_ = mw.WriteField("format", format)
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, testTS.URL+"/api/v1/import", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]interface{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestImportJSON(t *testing.T) {
	cleanTables(t)
	content := `[{"title":"导入任务1","description":"d1","status":"todo","priority":"high"},{"title":"导入任务2","status":"done"}]`
	resp, out := importFile(t, userTok, "tasks.json", content, "json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("JSON 导入应 200, got %d %v", resp.StatusCode, out)
	}
	// 导入的任务应可见
	_, list := doJSON(t, http.MethodGet, "/api/v1/tasks", userTok, nil)
	if tasks, _ := dataMap(list)["tasks"].([]interface{}); len(tasks) != 2 {
		t.Errorf("导入后应有 2 个任务: %v", list)
	}
}

func TestImportCSV(t *testing.T) {
	cleanTables(t)
	content := "title,status,priority\nCSV导入任务,todo,low\n"
	resp, out := importFile(t, userTok, "tasks.csv", content, "csv")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CSV 导入应 200, got %d %v", resp.StatusCode, out)
	}
	_, list := doJSON(t, http.MethodGet, "/api/v1/tasks", userTok, nil)
	if tasks, _ := dataMap(list)["tasks"].([]interface{}); len(tasks) != 1 {
		t.Errorf("CSV 导入后应有 1 个任务: %v", list)
	}
}

func TestImportInvalidFieldsSkipped(t *testing.T) {
	cleanTables(t)
	content := `[
		{"title":"合法任务","status":"todo","priority":"high"},
		{"title":"状态越界","status":"DONE","priority":"medium"},
		{"title":"优先级越界","status":"todo","priority":"urgent"},
		{"title":"坏日期","status":"todo","priority":"medium","due_at":"not-a-date"},
		{"title":"","status":"todo","priority":"medium"}
	]`
	resp, out := importFile(t, userTok, "tasks.json", content, "json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("含非法行的导入应 200（跳过非法行）, got %d %v", resp.StatusCode, out)
	}
	// 仅合法任务入库，非法枚举/坏日期/空标题均不得污染数据
	_, list := doJSON(t, http.MethodGet, "/api/v1/tasks", userTok, nil)
	if tasks, _ := dataMap(list)["tasks"].([]interface{}); len(tasks) != 1 {
		t.Errorf("应仅入库 1 个合法任务, got %v", list)
	}
}

func TestImportInvalidFormat(t *testing.T) {
	cleanTables(t)
	resp, _ := importFile(t, userTok, "tasks.json", `[{"title":"x"}]`, "xml")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("非法导入格式应 400, got %d", resp.StatusCode)
	}
}

// ---------------- 管理接口 ----------------

func TestAdminForbiddenForNormalUser(t *testing.T) {
	cleanTables(t)
	resp, _ := doJSON(t, http.MethodGet, "/api/v1/admin/users", userTok, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("普通用户访问 admin 应 403, got %d", resp.StatusCode)
	}
}

func TestAdminCreateAndListUsers(t *testing.T) {
	cleanTables(t)
	resp, out := doJSON(t, http.MethodPost, "/api/v1/admin/users", adminTok, map[string]string{
		"email": "newuser@test.local", "password": "NewUser@2026", "role": "user",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("admin 建用户应 201, got %d %v", resp.StatusCode, out)
	}
	newID := int(dataMap(out)["id"].(float64))

	resp, out = doJSON(t, http.MethodGet, "/api/v1/admin/users", adminTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("admin 列用户应 200, got %d", resp.StatusCode)
	}
	if users, _ := dataMap(out)["users"].([]interface{}); len(users) < 4 {
		t.Errorf("用户列表应含全部用户: %v", out)
	}

	// 新用户可登录
	body := []byte(`{"email":"newuser@test.local","password":"NewUser@2026"}`)
	httpReq, _ := http.NewRequest(http.MethodPost, testTS.URL+"/api/v1/auth/login", bytes.NewReader(body))
	httpReq.Header.Set("Content-Type", "application/json")
	loginResp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		t.Errorf("新建用户应能登录, got %d", loginResp.StatusCode)
	}

	// 锁定/解锁
	resp, _ = doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%d/lock", newID), adminTok, map[string]int{"duration_minutes": 1})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("锁定用户应 200, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%d/unlock", newID), adminTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("解锁用户应 200, got %d", resp.StatusCode)
	}

	// 重置密码
	resp, _ = doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%d/password", newID), adminTok, map[string]string{"new_password": "Reset@2026pass"})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("重置密码应 200, got %d", resp.StatusCode)
	}

	// 删除用户
	resp, _ = doJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/admin/users/%d", newID), adminTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("删除用户应 200, got %d", resp.StatusCode)
	}
}

func TestAdminLogsAndConfig(t *testing.T) {
	cleanTables(t)
	// 先产生一条 admin 动作日志
	doJSON(t, http.MethodPost, "/api/v1/admin/users", adminTok, map[string]string{
		"email": "loguser@test.local", "password": "LogUser@2026", "role": "user",
	})

	resp, _ := doJSON(t, http.MethodGet, "/api/v1/admin/logs/actions", adminTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("动作日志应 200, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodGet, "/api/v1/admin/logs/login", adminTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("登录日志应 200, got %d", resp.StatusCode)
	}

	// 配置读写
	resp, _ = doJSON(t, http.MethodGet, "/api/v1/admin/config", adminTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("读取配置应 200, got %d", resp.StatusCode)
	}
	// 配置读写：仅白名单内（运行期实际生效的登录防护键）可写
	resp, out := doJSON(t, http.MethodPut, "/api/v1/admin/config", adminTok, map[string]string{
		"key": "max_login_attempts", "value": "5", "description": "最大登录失败尝试次数",
	})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("写入配置应 200, got %d %v", resp.StatusCode, out)
	}
	resp, _ = doJSON(t, http.MethodPut, "/api/v1/admin/config", adminTok, map[string]string{
		"key": "test_key", "value": "test_value", "description": "非法键应被拒绝",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("写入白名单外配置键应 400, got %d", resp.StatusCode)
	}
}

// ---------------- 设备配对 ----------------

func TestDevicePairingFlow(t *testing.T) {
	cleanTables(t)
	resp, out := doJSON(t, http.MethodPost, "/api/v1/devices/pair/init", userTok, map[string]string{
		"device_type": "android", "device_id": "test-device-001",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("发起配对应 200, got %d %v", resp.StatusCode, out)
	}
	data := dataMap(out)
	if data["key"] == "" || data["server_url"] == "" {
		t.Errorf("配对响应应含 key 与 server_url: %v", data)
	}

	resp, _ = doJSON(t, http.MethodGet, "/api/v1/devices", userTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("设备列表应 200, got %d", resp.StatusCode)
	}
}

// ---------------- 响应安全头（经完整中间件链验证） ----------------

func TestSecurityHeadersViaServer(t *testing.T) {
	cleanTables(t)
	req, _ := http.NewRequest(http.MethodGet, testTS.URL+"/api/v1/health", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	checks := map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Content-Security-Policy": "default-src 'self'; img-src 'self' data:",
	}
	for k, want := range checks {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("安全头 %s = %q, want %q", k, got, want)
		}
	}
}

// 确保编译引用（db 包在清理辅助中使用）
var _ = db.DB
