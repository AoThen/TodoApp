package main

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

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

func TestTailnetPoolClaimOnAndroidPairing(t *testing.T) {
	cleanTables(t)
	setTailnetControlURL(t, "https://headscale.example.com")
	if n := addTailnetKeys(t, "tskey-pool-1"); n != 1 {
		t.Fatalf("应入库 1 条, got %d", n)
	}

	data := pairDevice(t, userTok, "android-tailnet-1")
	tn, ok := data["tailnet"].(map[string]interface{})
	if !ok {
		t.Fatalf("Android 配对响应应携带 tailnet 配置, got %v", data["tailnet"])
	}
	if tn["auth_key"] != "tskey-pool-1" || tn["control_url"] != "https://headscale.example.com" {
		t.Fatalf("tailnet 配置不符: %v", tn)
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
