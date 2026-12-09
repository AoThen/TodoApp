package websocket

import (
	"encoding/json"
	"testing"
	"time"

	gorillawebsocket "github.com/gorilla/websocket"

	"todoapp/internal/auth"
	"todoapp/internal/db"
)

// authedTestClient 构造一个已"鉴权"的客户端（直接置位，绕过程序化令牌校验），
// 供消息处理类单测使用
func authedTestClient(t *testing.T, hub *Hub, userID int64) *Client {
	t.Helper()
	c := NewClient(hub, nil)
	c.userID = userID
	c.email = "a@b.com"
	c.deviceID = "dev-1"
	c.token = "tok"
	c.authed = true
	c.encryptor = NewWebSocketEncryptor(false, "a@b.com", nil)
	return c
}

func TestSafeSend_Normal(t *testing.T) {
	ch := make(chan []byte, 1)
	if !safeSend(ch, []byte("hello")) {
		t.Error("expected sent=true for normal channel")
	}
	if got := string(<-ch); got != "hello" {
		t.Errorf("received %q, want hello", got)
	}
}

func TestSafeSend_BufferFull(t *testing.T) {
	ch := make(chan []byte, 1)
	ch <- []byte("occupied")
	if safeSend(ch, []byte("extra")) {
		t.Error("expected sent=false when buffer is full")
	}
}

func TestSafeSend_ClosedChannel(t *testing.T) {
	ch := make(chan []byte, 1)
	close(ch)
	// 向已关闭通道发送会 panic，safeSend 应恢复并返回 false，不得拖垮进程
	if safeSend(ch, []byte("x")) {
		t.Error("expected sent=false on closed channel")
	}
}

func TestNewClient_UnauthenticatedDefaults(t *testing.T) {
	hub := NewHub()
	c := NewClient(hub, nil)

	if c.hub != hub {
		t.Error("hub mismatch")
	}
	if cap(c.send) != 256 {
		t.Errorf("send cap = %d, want 256", cap(c.send))
	}
	if c.encryptor == nil {
		t.Error("encryptor should not be nil")
	}
	if c.authed {
		t.Error("新建客户端应处于未鉴权态")
	}
	if c.userID != 0 || c.token != "" {
		t.Error("未鉴权时身份字段应为空")
	}
}

// setupWebsocketTestDB 为 authenticate 的黑名单查询提供内存库
func setupWebsocketTestDB(t *testing.T) {
	t.Helper()
	t.Setenv("ENVIRONMENT", "development")
	if err := db.InitDB(":memory:"); err != nil {
		t.Fatalf("初始化测试数据库失败: %v", err)
	}
	db.DB.Close()
	if err := db.InitDB(":memory:"); err != nil {
		t.Fatalf("重新初始化测试数据库失败: %v", err)
	}
}

func TestAuthenticate_InvalidToken(t *testing.T) {
	hub := NewHub()
	c := NewClient(hub, nil)
	if err := c.authenticate(HandshakeReq{Type: "handshake"}); err == nil {
		t.Error("缺 token 应鉴权失败")
	}
	if err := c.authenticate(HandshakeReq{Type: "handshake", Token: "garbage"}); err == nil {
		t.Error("非法 token 应鉴权失败")
	}
}

func TestAuthenticate_RequiresDeviceKeyForEncryption(t *testing.T) {
	setupWebsocketTestDB(t)
	tok, err := auth.GenerateAccessToken("7", "a@b.com", time.Hour)
	if err != nil {
		t.Fatalf("生成令牌失败: %v", err)
	}
	hub := NewHub()
	c := NewClient(hub, nil)
	// 声明加密但未注入密钥解析器：应失败（fail-closed）
	err = c.authenticate(HandshakeReq{Type: "handshake", Token: tok, Encryption: true, DeviceID: "dev-1"})
	if err == nil {
		t.Error("缺少密钥解析器时加密握手应失败")
	}
}

func TestAuthenticate_SuccessRegistersAndSetsIdentity(t *testing.T) {
	setupWebsocketTestDB(t)
	tok, err := auth.GenerateAccessToken("7", "a@b.com", time.Hour)
	if err != nil {
		t.Fatalf("生成令牌失败: %v", err)
	}
	hub := NewHub()
	go hub.Run()
	c := NewClient(hub, nil)
	// 明文握手：无需密钥解析器
	if err := c.authenticate(HandshakeReq{Type: "handshake", Token: tok}); err != nil {
		t.Fatalf("鉴权应成功: %v", err)
	}
	if !c.authed || c.userID != 7 || c.email != "a@b.com" {
		t.Errorf("鉴权后身份未正确填充: authed=%v uid=%d email=%q", c.authed, c.userID, c.email)
	}
	// 注册经 hub 主循环异步生效，轮询等待
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !hub.IsUserConnected(7) {
		time.Sleep(5 * time.Millisecond)
	}
	if !hub.IsUserConnected(7) {
		t.Error("鉴权成功后客户端应注册到 hub")
	}
}

func TestAuthenticate_EnforceEncryptionRejectsPlain(t *testing.T) {
	setupWebsocketTestDB(t)
	tok, err := auth.GenerateAccessToken("7", "a@b.com", time.Hour)
	if err != nil {
		t.Fatalf("生成令牌失败: %v", err)
	}
	hub := NewHub()
	c := NewClient(hub, nil)
	c.SetEnforceEncryption(true)
	// 生产强制加密：握手声明不加密应被拒绝
	if err := c.authenticate(HandshakeReq{Type: "handshake", Token: tok, Encryption: false}); err == nil {
		t.Error("强制加密下明文握手应被拒绝")
	}
}

func TestSendMessage_EnqueuesSerialized(t *testing.T) {
	c := authedTestClient(t, NewHub(), 1)
	msg := Message{Type: "test", Timestamp: "now", MessageID: "m1"}

	if err := c.SendMessage(msg); err != nil {
		t.Fatalf("SendMessage error: %v", err)
	}

	data := <-c.send
	var got Message
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Type != "test" {
		t.Errorf("type = %q, want test", got.Type)
	}
	if got.MessageID != "m1" {
		t.Errorf("message_id = %q, want m1", got.MessageID)
	}
}

func TestSendNotification(t *testing.T) {
	c := authedTestClient(t, NewHub(), 1)

	if err := c.SendNotification(map[string]interface{}{"title": "hi"}); err != nil {
		t.Fatalf("SendNotification error: %v", err)
	}

	data := <-c.send
	var got Message
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Type != "notification" {
		t.Errorf("type = %q, want notification", got.Type)
	}
	if got.Data["title"] != "hi" {
		t.Errorf("data.title = %v, want hi", got.Data)
	}
}

func TestSendError(t *testing.T) {
	c := authedTestClient(t, NewHub(), 1)
	c.sendError("boom")

	data := <-c.send
	var got Message
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Type != "error" {
		t.Errorf("type = %q, want error", got.Type)
	}
	if got.Data["error"] != "boom" {
		t.Errorf("data.error = %v, want boom", got.Data)
	}
}

func TestSendPong(t *testing.T) {
	c := authedTestClient(t, NewHub(), 1)
	c.sendPong()

	data := <-c.send
	var got Message
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Type != "pong" {
		t.Errorf("type = %q, want pong", got.Type)
	}
}

func TestHandleMessage_RequiresAuthFirst(t *testing.T) {
	// 未鉴权客户端：非握手消息一律拒绝
	c := NewClient(NewHub(), nil)
	data, _ := json.Marshal(Message{Type: "ping"})
	if err := c.handleMessage(gorillawebsocket.TextMessage, data); err == nil {
		t.Error("未鉴权时非握手消息应报错")
	}
}

func TestHandleMessage_InvalidJSON(t *testing.T) {
	c := authedTestClient(t, NewHub(), 1)
	if err := c.handleMessage(gorillawebsocket.TextMessage, []byte("not-json")); err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestHandleMessage_Ping(t *testing.T) {
	c := authedTestClient(t, NewHub(), 1)
	data, _ := json.Marshal(Message{Type: "ping"})

	if err := c.handleMessage(gorillawebsocket.TextMessage, data); err != nil {
		t.Fatalf("handleMessage error: %v", err)
	}

	got := <-c.send
	var msg Message
	if err := json.Unmarshal(got, &msg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if msg.Type != "pong" {
		t.Errorf("type = %q, want pong", msg.Type)
	}
}

func TestHandleMessage_UnknownType_NoError(t *testing.T) {
	c := authedTestClient(t, NewHub(), 1)
	data, _ := json.Marshal(Message{Type: "unknown-type"})
	if err := c.handleMessage(gorillawebsocket.TextMessage, data); err != nil {
		t.Errorf("unknown type should not error, got %v", err)
	}
}

func TestHandleMessage_BinaryNoEncryption(t *testing.T) {
	// 未加密模式下，二进制消息按原文解析，等价于文本消息
	c := authedTestClient(t, NewHub(), 1)
	data, _ := json.Marshal(Message{Type: "ping"})

	if err := c.handleMessage(gorillawebsocket.BinaryMessage, data); err != nil {
		t.Fatalf("binary no-encrypt error: %v", err)
	}

	got := <-c.send
	var msg Message
	if err := json.Unmarshal(got, &msg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if msg.Type != "pong" {
		t.Errorf("type = %q, want pong", msg.Type)
	}
}

func TestHandleHandshake_Success(t *testing.T) {
	c := authedTestClient(t, NewHub(), 1)
	data, _ := json.Marshal(Message{Type: "handshake"})

	if err := c.handleHandshake(data); err != nil {
		t.Fatalf("handleHandshake error: %v", err)
	}

	got := <-c.send
	var resp HandshakeResp
	if err := json.Unmarshal(got, &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Type != "handshake" {
		t.Errorf("type = %q, want handshake", resp.Type)
	}
	if resp.EncryptionEnabled {
		t.Error("encryption_enabled should be false in no-encrypt mode")
	}
}

func TestHandleHandshake_InvalidJSON(t *testing.T) {
	c := authedTestClient(t, NewHub(), 1)
	if err := c.handleHandshake([]byte("not-json")); err == nil {
		t.Error("expected error for invalid handshake JSON")
	}
}

func TestHandleHandshake_WrongType(t *testing.T) {
	c := authedTestClient(t, NewHub(), 1)
	data, _ := json.Marshal(Message{Type: "ping"})
	if err := c.handleHandshake(data); err == nil {
		t.Error("expected error for non-handshake type")
	}
}

// TestHandleMessage_FirstHandshakeAuthenticatesThenNegotiates 验证首条握手消息
// 同时完成鉴权与加密协商
func TestHandleMessage_FirstHandshakeAuthenticatesThenNegotiates(t *testing.T) {
	setupWebsocketTestDB(t)
	tok, err := auth.GenerateAccessToken("7", "a@b.com", time.Hour)
	if err != nil {
		t.Fatalf("生成令牌失败: %v", err)
	}
	hub := NewHub()
	go hub.Run()
	c := NewClient(hub, nil)

	// 构造首条握手（明文文本帧），携带 token
	data, _ := json.Marshal(HandshakeReq{Type: "handshake", Token: tok})
	if err := c.handleMessage(gorillawebsocket.TextMessage, data); err != nil {
		t.Fatalf("首条握手鉴权+协商应成功: %v", err)
	}
	if !c.authed || c.userID != 7 {
		t.Errorf("首条握手后应已鉴权: authed=%v uid=%d", c.authed, c.userID)
	}
	// 握手响应已投递
	select {
	case <-c.send:
	default:
		t.Error("应已发送握手响应")
	}
}
