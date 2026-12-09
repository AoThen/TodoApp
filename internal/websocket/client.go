package websocket

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	gorillawebsocket "github.com/gorilla/websocket"

	"todoapp/internal/auth"
	"todoapp/internal/crypto"
	"todoapp/internal/db"
)

const (
	writeWait        = 10 * time.Second
	pongWait         = 60 * time.Second
	pingPeriod       = (pongWait * 9) / 10
	maxMessageSize   = 1024 * 1024 // 1MB
	handshakeTimeout = 10 * time.Second // 首条握手鉴权超时：未按时认证即断开，防未鉴权连接滞留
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
	hub     *Hub
	conn    *gorillawebsocket.Conn
	send    chan []byte
	encryptor *WebSocketEncryptor

	// 首条消息鉴权（URL 零凭证）：token/device_id/encryption 随首条 handshake 消息送达，
	// 认证成功后填充身份并注册到 hub。encryptor/token/authed 会在 ReadPump 与
	// WritePump/PongHandler 间并发读写，统一由 stateMu 保护
	stateMu   sync.RWMutex
	userID    int64
	email     string
	deviceID  string
	token     string
	authed    bool

	// resolveDeviceKey 由处理器注入：按 (用户, 设备) 解析该设备密钥管理器（fail-closed）
	resolveDeviceKey func(userID int, deviceID string) (*crypto.CryptoManager, error)

	// enforceEncryption 为 true（生产环境）时，握手声明 encryption=false 直接拒绝
	enforceEncryption bool
}

// NewClient 创建未鉴权客户端：加密通道暂为明文就绪态，authenticate 成功后切换。
// userID/email/deviceID/token 均在首条 handshake 鉴权成功后填充，连接建立时未知。
func NewClient(hub *Hub, conn *gorillawebsocket.Conn) *Client {
	return &Client{
		hub:       hub,
		conn:      conn,
		send:      make(chan []byte, 256),
		encryptor: NewWebSocketEncryptor(false, "", nil),
	}
}

// SetDeviceKeyResolver 注入设备密钥解析器（连接启动前调用）
func (c *Client) SetDeviceKeyResolver(fn func(userID int, deviceID string) (*crypto.CryptoManager, error)) {
	c.resolveDeviceKey = fn
}

// SetEnforceEncryption 生产环境强制加密：握手声明 encryption=false 时拒绝（连接启动前调用）
func (c *Client) SetEnforceEncryption(enforce bool) {
	c.enforceEncryption = enforce
}

// authenticate 依据首条握手消息完成令牌鉴权与设备密钥解析，成功后注册到 hub。
// 返回错误时调用方应关闭连接；成功则后续消息走正常处理路径。
func (c *Client) authenticate(req HandshakeReq) error {
	if req.Token == "" {
		return errors.New("握手缺少令牌")
	}
	claims, err := auth.ValidateToken(req.Token)
	if err != nil || claims.TokenType != "access" {
		return errors.New("无效的令牌")
	}
	// 登出/吊销的令牌在握手阶段即拒绝，不留长连接
	if blacklisted, blErr := db.IsTokenBlacklisted(req.Token); blErr != nil {
		return blErr
	} else if blacklisted {
		return errors.New("令牌已失效")
	}
	userID, err := strconv.Atoi(claims.UserID)
	if err != nil {
		return errors.New("无效的用户ID")
	}

	var cm *crypto.CryptoManager
	if c.enforceEncryption && !req.Encryption {
		return errors.New("生产环境必须启用加密WebSocket连接")
	}
	if req.Encryption {
		if req.DeviceID == "" {
			return errors.New("缺少设备标识")
		}
		if c.resolveDeviceKey == nil {
			return errors.New("设备密钥解析不可用")
		}
		if cm, err = c.resolveDeviceKey(userID, req.DeviceID); err != nil {
			return err
		}
	}

	// 切换到已鉴权态（WritePump/PongHandler 可能并发读取加密通道与令牌）
	c.stateMu.Lock()
	c.userID = int64(userID)
	c.email = claims.Email
	c.deviceID = req.DeviceID
	c.token = req.Token
	c.encryptor = NewWebSocketEncryptor(req.Encryption, claims.Email, cm)
	c.authed = true
	c.stateMu.Unlock()

	// 注册在鉴权成功之后：未鉴权连接不进广播表，CloseDevice/IsUserConnected 也看不到它。
	// userID/deviceID 在此写后不再变更，经 hub 注册通道的 happens-before 对 hub 安全
	c.hub.Register(c)
	return nil
}

// getToken 返回当前令牌（心跳复验用；鉴权前为空跳过复验）
func (c *Client) getToken() string {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.token
}

// isAuthed 返回是否已完成首条握手鉴权（Pong 续命门控用）
func (c *Client) isAuthed() bool {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.authed
}

// getEmail 返回所属用户邮箱（并发读保护）
func (c *Client) getEmail() string {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.email
}

// getEncryptor 返回当前加密通道（WritePump 发送前调用）
func (c *Client) getEncryptor() *WebSocketEncryptor {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.encryptor
}

// ReadPump 读取消息循环
func (c *Client) ReadPump() {
	defer func() {
		c.hub.Unregister(c)
		c.conn.Close()
	}()

	c.conn.SetReadLimit(maxMessageSize)
	// 握手鉴权超时：首条消息必须在 handshakeTimeout 内完成，随后放宽到心跳周期
	_ = c.conn.SetReadDeadline(time.Now().Add(handshakeTimeout))
	c.conn.SetPongHandler(func(string) error {
		// 未鉴权连接收到 Pong 不得放宽到心跳周期，否则攻击者可用 Pong 帧无限续命、
		// 架空握手超时（预鉴权 DoS）：未鉴权时维持握手窗口
		authenticated := c.isAuthed()
		extend := handshakeTimeout
		if authenticated {
			extend = pongWait
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(extend))
		// 周期性复验令牌:登出/拉黑后命中的长连接应立即断开
		// (每收到一次 pong 触发一次,pongWait*0.9≈54s)
		if token := c.getToken(); token != "" {
			if revoked, err := db.IsTokenBlacklisted(token); err == nil && revoked {
				log.Printf("websocket 令牌已失效,主动断开: user=%s", c.getEmail())
				_ = c.conn.Close()
			}
		}
		return nil
	})

	for {
		messageType, message, err := c.conn.ReadMessage()
		if err != nil {
			// 读取失败（含意外关闭、握手超时）仅记录，不中断流程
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

			// 加密后发送（鉴权前为明文就绪态，authenticate 后切换为设备密钥加密）
			encryptor := c.getEncryptor()
			encrypted, err := encryptor.EncryptMessage(message)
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
	// 二进制帧：鉴权后为设备密钥加密；鉴权前加密通道未就绪，按明文解析（非握手即报错）
	if messageType == gorillawebsocket.BinaryMessage {
		decrypted, err := c.getEncryptor().DecryptMessage(data)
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

	c.stateMu.RLock()
	authed := c.authed
	c.stateMu.RUnlock()

	if !authed {
		// 未鉴权：只接受握手消息（携带 token/device_id/encryption），其余消息忽略
		if msg.Type != "handshake" {
			return errors.New("需先完成握手鉴权")
		}
		var req HandshakeReq
		if err := json.Unmarshal(data, &req); err != nil {
			return err
		}
		if err := c.authenticate(req); err != nil {
			log.Printf("websocket 鉴权失败: %v", err)
			_ = c.conn.Close()
			return err
		}
		// 鉴权成功：读超时从握手窗口放宽到心跳周期（conn 为 nil 的单测环境跳过）
		if c.conn != nil {
			_ = c.conn.SetReadDeadline(time.Now().Add(pongWait))
		}
	}

	// 处理握手（首次握手在鉴权成功后执行；客户端重试握手时重复协商无害）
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

// handleHandshake 处理握手（加密协商）
func (c *Client) handleHandshake(data []byte) error {
	encryptor := c.getEncryptor()
	if err := encryptor.ProcessHandshake(data); err != nil {
		return err
	}

	// 发送握手响应
	resp, err := encryptor.CreateHandshakeResponse()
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
