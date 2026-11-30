package websocket

import (
	"encoding/json"
	"testing"

	gorillawebsocket "github.com/gorilla/websocket"
)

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

func TestNewClient_Fields(t *testing.T) {
	hub := NewHub()
	c := NewClient(hub, nil, 7, "a@b.com", "dev-1", "tok", false, nil)

	if c.hub != hub {
		t.Error("hub mismatch")
	}
	if c.userID != 7 {
		t.Errorf("userID = %d, want 7", c.userID)
	}
	if c.email != "a@b.com" {
		t.Errorf("email = %q, want a@b.com", c.email)
	}
	if c.deviceID != "dev-1" {
		t.Errorf("deviceID = %q, want dev-1", c.deviceID)
	}
	if c.token != "tok" {
		t.Errorf("token = %q, want tok", c.token)
	}
	if cap(c.send) != 256 {
		t.Errorf("send cap = %d, want 256", cap(c.send))
	}
	if c.encryptor == nil {
		t.Error("encryptor should not be nil")
	}
}

func TestSendMessage_EnqueuesSerialized(t *testing.T) {
	c := NewClient(NewHub(), nil, 1, "e", "d", "t", false, nil)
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
	c := NewClient(NewHub(), nil, 1, "e", "d", "t", false, nil)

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
		t.Errorf("data.title = %v, want hi", got.Data["title"])
	}
}

func TestSendError(t *testing.T) {
	c := NewClient(NewHub(), nil, 1, "e", "d", "t", false, nil)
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
		t.Errorf("data.error = %v, want boom", got.Data["error"])
	}
}

func TestSendPong(t *testing.T) {
	c := NewClient(NewHub(), nil, 1, "e", "d", "t", false, nil)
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

func TestHandleMessage_InvalidJSON(t *testing.T) {
	c := NewClient(NewHub(), nil, 1, "e", "d", "t", false, nil)
	if err := c.handleMessage(gorillawebsocket.TextMessage, []byte("not-json")); err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestHandleMessage_Ping(t *testing.T) {
	c := NewClient(NewHub(), nil, 1, "e", "d", "t", false, nil)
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
	c := NewClient(NewHub(), nil, 1, "e", "d", "t", false, nil)
	data, _ := json.Marshal(Message{Type: "unknown-type"})
	if err := c.handleMessage(gorillawebsocket.TextMessage, data); err != nil {
		t.Errorf("unknown type should not error, got %v", err)
	}
}

func TestHandleMessage_BinaryNoEncryption(t *testing.T) {
	// 未加密模式下，二进制消息按原文解析，等价于文本消息
	c := NewClient(NewHub(), nil, 1, "e", "d", "t", false, nil)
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
	c := NewClient(NewHub(), nil, 1, "e", "d", "t", false, nil)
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
	c := NewClient(NewHub(), nil, 1, "e", "d", "t", false, nil)
	if err := c.handleHandshake([]byte("not-json")); err == nil {
		t.Error("expected error for invalid handshake JSON")
	}
}

func TestHandleHandshake_WrongType(t *testing.T) {
	c := NewClient(NewHub(), nil, 1, "e", "d", "t", false, nil)
	data, _ := json.Marshal(Message{Type: "ping"})
	if err := c.handleHandshake(data); err == nil {
		t.Error("expected error for non-handshake type")
	}
}
