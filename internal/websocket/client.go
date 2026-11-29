package websocket

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	gorillawebsocket "github.com/gorilla/websocket"

	"todoapp/internal/crypto"
	"todoapp/internal/db"
)

const (
	writeWait      = 10 * time.Second
	pongWait       = 60 * time.Second
	pingPeriod     = (pongWait * 9) / 10
	maxMessageSize = 1024 * 1024 // 1MB
)

// wsAllowedOrigins WebSocket Origin 白名单（仅在服务启动前通过 SetAllowedOrigins 配置一次）
var wsAllowedOrigins []string

// SetAllowedOrigins 配置 WebSocket 允许的 Origin 白名单（生产环境必须设置，防止跨站 WebSocket 劫持）
func SetAllowedOrigins(origins []string) {
	wsAllowedOrigins = origins
}

// Upgrader WebSocket升级器（导出供外部使用）
var Upgrader = gorillawebsocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		// 无 Origin 头:非浏览器客户端(如安卓 OkHttp),不存在跨站 CSRF 面,放行
		if origin == "" {
			return true
		}
		// 配置了白名单:仅放行白名单内的浏览器 Origin
		if len(wsAllowedOrigins) > 0 {
			for _, allowed := range wsAllowedOrigins {
				if strings.EqualFold(origin, allowed) {
					return true
				}
			}
			return false
		}
		// 未配置白名单:浏览器请求仅在非生产环境放行;生产环境 fail-closed
		return os.Getenv("ENVIRONMENT") != "production"
	},
}

// safeSend 向发送通道非阻塞投递消息；通道已关闭（连接正被清理）时恢复 panic，避免拖垮进程
func safeSend(ch chan []byte, data []byte) (sent bool) {
	defer func() {
		if recover() != nil {
			sent = false
		}
	}()
	select {
	case ch <- data:
		return true
	default:
		return false
	}
}

// Message WebSocket消息结构
type Message struct {
	Type      string                 `json:"type"`
	Data      map[string]interface{} `json:"data,omitempty"`
	Timestamp string                 `json:"timestamp"`
	MessageID string                 `json:"message_id,omitempty"`
	Error     string                 `json:"error,omitempty"`
}

// Client WebSocket客户端连接
type Client struct {
	hub       *Hub
	conn      *gorillawebsocket.Conn
	userID    int64
	email     string
	deviceID  string
	token     string
	send      chan []byte
	encryptor *WebSocketEncryptor
}

// NewClient 创建新客户端（cm 为该连接所属设备的密钥管理器）
func NewClient(hub *Hub, conn *gorillawebsocket.Conn, userID int64, email, deviceID, token string, encryptionEnabled bool, cm *crypto.CryptoManager) *Client {
	return &Client{
		hub:       hub,
		conn:      conn,
		userID:    userID,
		email:     email,
		deviceID:  deviceID,
		token:     token,
		send:      make(chan []byte, 256),
		encryptor: NewWebSocketEncryptor(encryptionEnabled, email, cm),
	}
}

// ReadPump 读取消息循环
func (c *Client) ReadPump() {
	defer func() {
		c.hub.Unregister(c)
		c.conn.Close()
	}()

	c.conn.SetReadLimit(maxMessageSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		_ = c.conn.SetReadDeadline(time.Now().Add(pongWait))
		// 周期性复验令牌:登出/拉黑后命中的长连接应立即断开
		// (每收到一次 pong 触发一次,pongWait*0.9≈54s)
		if c.token != "" {
			if revoked, err := db.IsTokenBlacklisted(c.token); err == nil && revoked {
				log.Printf("websocket 令牌已失效,主动断开: user=%s", c.email)
				_ = c.conn.Close()
			}
		}
		return nil
	})

	for {
		messageType, message, err := c.conn.ReadMessage()
		if err != nil {
			// 读取失败（含意外关闭）仅记录，不中断流程
			log.Printf("websocket 读取错误: %v", err)
			break
		}

		// 处理消息
		if err := c.handleMessage(messageType, message); err != nil {
			c.sendError("消息处理失败")
		}
	}
}

// WritePump 发送消息循环
func (c *Client) WritePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		c.conn.Close()
	}()

	for {
		select {
		case message, ok := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				_ = c.conn.WriteMessage(gorillawebsocket.CloseMessage, []byte{})
				return
			}

			// 加密后发送
			encrypted, err := c.encryptor.EncryptMessage(message)
			if err != nil {
				// Log error
				continue
			}

			if err := c.conn.WriteMessage(gorillawebsocket.BinaryMessage, encrypted); err != nil {
				return
			}

		case <-ticker.C:
			c.sendPing()
		}
	}
}

// handleMessage 处理接收到的消息
func (c *Client) handleMessage(messageType int, data []byte) error {
	// 如果是二进制消息，先解密
	if messageType == gorillawebsocket.BinaryMessage {
		decrypted, err := c.encryptor.DecryptMessage(data)
		if err != nil {
			return err
		}
		data = decrypted
	}

	// 解析JSON
	var msg Message
	if err := json.Unmarshal(data, &msg); err != nil {
		return err
	}

	// 处理握手
	if msg.Type == "handshake" {
		return c.handleHandshake(data)
	}

	// 其他消息类型处理
	switch msg.Type {
	case "ping":
		c.sendPong()
	case "subscribe":
		// 处理订阅请求
	case "unsubscribe":
		// 处理取消订阅
	default:
		// Log unknown message type
	}

	return nil
}

// handleHandshake 处理握手
func (c *Client) handleHandshake(data []byte) error {
	if err := c.encryptor.ProcessHandshake(data); err != nil {
		return err
	}

	// 发送握手响应
	resp, err := c.encryptor.CreateHandshakeResponse()
	if err != nil {
		return err
	}

	respData, err := json.Marshal(resp)
	if err != nil {
		return err
	}

	// 握手消息不加密（或可选加密）；缓冲满时丢弃，客户端会重试握手
	safeSend(c.send, respData)

	return nil
}

// sendPing 发送ping
func (c *Client) sendPing() {
	_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
	// 发送失败仅忽略，连接生命周期由读写循环管理
	_ = c.conn.WriteMessage(gorillawebsocket.PingMessage, nil)
}

// sendPong 发送pong
func (c *Client) sendPong() {
	msg := Message{
		Type:      "pong",
		Timestamp: time.Now().Format(time.RFC3339),
	}
	_ = c.SendMessage(msg)
}

// sendError 发送错误消息
func (c *Client) sendError(errMsg string) {
	msg := Message{
		Type:      "error",
		Data:      map[string]interface{}{"error": errMsg},
		Timestamp: time.Now().Format(time.RFC3339),
	}
	_ = c.SendMessage(msg)
}

// SendMessage 发送消息（自动加密）
func (c *Client) SendMessage(msg Message) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}

	// 非阻塞发送，缓冲满或通道已关闭时静默丢弃
	safeSend(c.send, data)

	return nil
}

// SendNotification 发送通知消息（便捷方法）
func (c *Client) SendNotification(notif map[string]interface{}) error {
	msg := Message{
		Type:      "notification",
		Data:      notif,
		Timestamp: time.Now().Format(time.RFC3339),
	}
	return c.SendMessage(msg)
}
