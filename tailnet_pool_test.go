package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"todoapp/internal/crypto"
	"todoapp/internal/db"
)

// setTailnetControlURL 经管理面板配置接口写入控制面地址
func setTailnetControlURL(t *testing.T, url string) {
	t.Helper()
	resp, out := doJSON(t, http.MethodPut, "/api/v1/admin/config", adminTok, map[string]string{
		"key": "tailnet_control_url", "value": url,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("设置控制面地址应 200, got %d %v", resp.StatusCode, out)
	}
}

// addTailnetKeys 经管理面板批量录入 AuthKey，返回实际入库条数
func addTailnetKeys(t *testing.T, keys ...string) int {
	t.Helper()
	resp, out := doJSON(t, http.MethodPost, "/api/v1/admin/tailnet/keys", adminTok, map[string]interface{}{
		"keys": keys,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("录入密钥应 200, got %d %v", resp.StatusCode, out)
	}
	n, _ := dataMap(out)["inserted"].(float64)
	return int(n)
}

// pairDeviceAndUnwrapTailnet 配对 Android 设备并用客户端临时私钥解出内网配置。
// 同时断言响应中不出现明文 auth_key / control_url。
func pairDeviceAndUnwrapTailnet(t *testing.T, token, deviceID string) (map[string]interface{}, map[string]string) {
	t.Helper()
	clientPub, clientPriv, clientDER := testClientKeyPair(t)
	_, out := doJSON(t, http.MethodPost, "/api/v1/devices/pair/init", token, map[string]string{
		"device_type": "android", "device_id": deviceID,
	})
	key, _ := dataMap(out)["key"].(string)
	if key == "" {
		t.Fatalf("init 配对应返回 key: %v", out)
	}
	resp, out := doJSON(t, http.MethodPost, "/api/v1/devices/pair", token, map[string]string{
		"key": key, "device_type": "android", "device_id": deviceID, "client_public_key": clientPub,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pair 应 200, got %d %v", resp.StatusCode, out)
	}
	data := dataMap(out)
	tn, ok := data["tailnet"].(map[string]interface{})
	if !ok {
		t.Fatalf("Android 配对响应应携带 tailnet 配置, got %v", data["tailnet"])
	}
	if _, leaked := tn["auth_key"]; leaked {
		t.Fatalf("tailnet 响应不应明文携带 auth_key: %v", tn)
	}
	if _, leaked := tn["control_url"]; leaked {
		t.Fatalf("tailnet 响应不应明文携带 control_url: %v", tn)
	}
	wrapped, _ := tn["wrapped_config"].(string)
	serverPub, _ := tn["server_public_key"].(string)
	nonce, _ := tn["nonce"].(string)
	if wrapped == "" || serverPub == "" || nonce == "" {
		t.Fatalf("tailnet 信封字段不完整: %v", tn)
	}
	plain, err := crypto.UnwrapPairingConfig(clientPriv, clientDER, serverPub, wrapped, nonce, deviceID, key)
	if err != nil {
		t.Fatalf("解包内网配置失败: %v", err)
	}
	var cfg map[string]string
	if err := json.Unmarshal([]byte(plain), &cfg); err != nil {
		t.Fatalf("内网配置 JSON 无效: %v", err)
	}
	return data, cfg
}

func TestTailnetPoolClaimOnAndroidPairing(t *testing.T) {
	cleanTables(t)
	setTailnetControlURL(t, "https://headscale.example.com")
	if n := addTailnetKeys(t, "tskey-pool-1"); n != 1 {
		t.Fatalf("应入库 1 条, got %d", n)
	}

	_, cfg := pairDeviceAndUnwrapTailnet(t, userTok, "android-tailnet-1")
	if cfg["auth_key"] != "tskey-pool-1" || cfg["control_url"] != "https://headscale.example.com" {
		t.Fatalf("解包出的 tailnet 配置不符: %v", cfg)
	}

	// 池已耗尽：第二次配对优雅降级为 null（不阻断配对本身）
	data2 := pairDevice(t, userTok, "android-tailnet-2")
	if data2["tailnet"] != nil {
		t.Errorf("池空时 tailnet 应为 null, got %v", data2["tailnet"])
	}
}

func TestTailnetPairingWithoutControlURL(t *testing.T) {
	cleanTables(t)
	// 只录入密钥、不配置控制面地址：不应下发（且不应被消费）
	if n := addTailnetKeys(t, "tskey-nourl-1"); n != 1 {
		t.Fatalf("应入库 1 条, got %d", n)
	}
	data := pairDevice(t, userTok, "android-nourl-1")
	if data["tailnet"] != nil {
		t.Errorf("未配置控制面地址时 tailnet 应为 null, got %v", data["tailnet"])
	}
	items, err := db.ListTailnetAuthKeys()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Status != "available" {
		t.Errorf("无控制面地址时密钥不应被认领: %+v", items)
	}
}

func TestTailnetWebPairingGetsNoTailnet(t *testing.T) {
	cleanTables(t)
	setTailnetControlURL(t, "https://headscale.example.com")
	addTailnetKeys(t, "tskey-web-1")

	// Web 设备配对（device_type=web）不下发内网配置（网页无 tsnet 集成）
	clientPub, _, _ := testClientKeyPair(t)
	_, out := doJSON(t, http.MethodPost, "/api/v1/devices/pair/init", userTok, map[string]string{
		"device_type": "web", "device_id": "web-tailnet-1",
	})
	key, _ := dataMap(out)["key"].(string)
	resp, out := doJSON(t, http.MethodPost, "/api/v1/devices/pair", userTok, map[string]string{
		"key": key, "device_type": "web", "device_id": "web-tailnet-1", "client_public_key": clientPub,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Web 配对应 200, got %d %v", resp.StatusCode, out)
	}
	if dataMap(out)["tailnet"] != nil {
		t.Errorf("Web 配对不应下发 tailnet, got %v", dataMap(out)["tailnet"])
	}
}

func TestTailnetControlURLValidation(t *testing.T) {
	cleanTables(t)
	resp, _ := doJSON(t, http.MethodPut, "/api/v1/admin/config", adminTok, map[string]string{
		"key": "tailnet_control_url", "value": "not-a-url",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("非 URL 控制面地址应 400, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodPut, "/api/v1/admin/config", adminTok, map[string]string{
		"key": "tailnet_control_url", "value": "ftp://headscale.example.com",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("ftp 协议控制面地址应 400, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodPut, "/api/v1/admin/config", adminTok, map[string]string{
		"key": "tailnet_control_url", "value": "http://headscale.local:8080",
	})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("http 控制面地址应放行, got %d", resp.StatusCode)
	}
	// 登录防护三键的数字校验不受新分支影响
	resp, _ = doJSON(t, http.MethodPut, "/api/v1/admin/config", adminTok, map[string]string{
		"key": "max_login_attempts", "value": "abc",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("数字键非数字值应仍 400, got %d", resp.StatusCode)
	}
}

func TestTailnetPoolAdminCRUD(t *testing.T) {
	cleanTables(t)
	// 同批重复 + 空值去重：仅 2 条有效
	if n := addTailnetKeys(t, "tskey-a", "tskey-a", " tskey-b ", ""); n == 0 {
		t.Fatal("录入不应为 0")
	} else if n != 2 {
		t.Errorf("去重后应入库 2 条, got %d", n)
	}

	resp, out := doJSON(t, http.MethodGet, "/api/v1/admin/tailnet/keys", adminTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("列表应 200, got %d %v", resp.StatusCode, out)
	}
	keys := dataMap(out)["keys"].([]interface{})
	if len(keys) != 2 {
		t.Fatalf("列表应 2 条, got %d", len(keys))
	}
	firstID := int(keys[0].(map[string]interface{})["id"].(float64))
	if masked, _ := keys[0].(map[string]interface{})["key_value"].(string); masked != "…" {
		t.Errorf("管理端列表应返回脱敏 key， got %q", masked)
	}

	// 删除未认领条目成功；重复删除 404
	resp, _ = doJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/admin/tailnet/keys/%d", firstID), adminTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("删除未认领条目应 200, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/admin/tailnet/keys/%d", firstID), adminTok, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("重复删除应 404, got %d", resp.StatusCode)
	}

	// 非管理员无权访问
	resp, _ = doJSON(t, http.MethodGet, "/api/v1/admin/tailnet/keys", userTok, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("非管理员应 403, got %d", resp.StatusCode)
	}
}

func TestTailnetKeyReleaseForReissue(t *testing.T) {
	cleanTables(t)
	setTailnetControlURL(t, "https://headscale.example.com")
	addTailnetKeys(t, "tskey-release-1")

	_, first := pairDeviceAndUnwrapTailnet(t, userTok, "android-release-1")
	if first["auth_key"] != "tskey-release-1" {
		t.Fatalf("首次配对应认领密钥, got %v", first)
	}
	items, err := db.ListTailnetAuthKeys()
	if err != nil || len(items) != 1 || items[0].Status != "claimed" {
		t.Fatalf("配对后密钥应已认领: %+v, err=%v", items, err)
	}

	resp, out := doJSON(t, http.MethodPost,
		fmt.Sprintf("/api/v1/admin/tailnet/keys/%d/release", items[0].ID), adminTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("释放已认领密钥应 200, got %d %v", resp.StatusCode, out)
	}
	items, _ = db.ListTailnetAuthKeys()
	if len(items) != 1 || items[0].Status != "available" || items[0].ClaimedByDeviceID != "" {
		t.Fatalf("释放后应回到可用池且清空绑定: %+v", items)
	}

	// 尚未重新认领时重复释放 404（重新下发后条目再次为 claimed，释放应成功）
	resp, _ = doJSON(t, http.MethodPost,
		fmt.Sprintf("/api/v1/admin/tailnet/keys/%d/release", items[0].ID), adminTok, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("重复释放应 404, got %d", resp.StatusCode)
	}

	_, second := pairDeviceAndUnwrapTailnet(t, userTok, "android-release-2")
	if second["auth_key"] != "tskey-release-1" {
		t.Errorf("释放后应可重新下发同一密钥, got %v", second)
	}
}

func TestTailnetClaimConcurrency(t *testing.T) {
	cleanTables(t)
	const total = 10
	keys := make([]string, 0, total)
	for i := 0; i < total; i++ {
		keys = append(keys, fmt.Sprintf("tskey-conc-%d", i))
	}
	if _, err := db.AddTailnetAuthKeys(keys); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	claimed := map[string]bool{}
	successes := 0
	for i := 0; i < 2*total; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			key, ok, err := db.ClaimTailnetAuthKey(fmt.Sprintf("conc-dev-%d", n))
			if err != nil {
				t.Errorf("认领失败: %v", err)
				return
			}
			if ok {
				mu.Lock()
				claimed[key] = true
				successes++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if successes != total {
		t.Errorf("并发认领成功数应为 %d, got %d", total, successes)
	}
	if len(claimed) != total {
		t.Errorf("认领密钥应互不重复, distinct=%d", len(claimed))
	}
}
