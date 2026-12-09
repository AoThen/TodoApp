package websocket

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"

	"todoapp/internal/crypto"
)

// WebSocketEncryptor WebSocket加密管理器
type WebSocketEncryptor struct {
	cm       *crypto.CryptoManager
	enabled  bool
	ready    bool
	clientID string
}

// HandshakeReq 握手请求。token/device_id 为 URL 零凭证方案下的首条消息鉴权字段：
// 浏览器 WebSocket API 无法设置自定义头，令牌不再走 query/子协议/Authorization，
// 统一随首条明文握手消息送达
type HandshakeReq struct {
	Type        string `json:"type"`
	Encryption  bool   `json:"encryption"`
	Token       string `json:"token"`
	DeviceID    string `json:"device_id"`
	ClientNonce string `json:"client_nonce,omitempty"`
}

// HandshakeResp 握手响应
type HandshakeResp struct {
	Type              string `json:"type"`
	EncryptionEnabled bool   `json:"encryption_enabled"`
	ServerNonce       string `json:"server_nonce,omitempty"`
	Timestamp         string `json:"timestamp"`
}

// NewWebSocketEncryptor 创建加密器（cm 为该连接所属设备的密钥管理器）
func NewWebSocketEncryptor(enabled bool, clientID string, cm *crypto.CryptoManager) *WebSocketEncryptor {
	return &WebSocketEncryptor{
		cm:       cm,
		enabled:  enabled,
		clientID: clientID,
		ready:    !enabled, // 不加密模式下直接就绪
	}
}

// EncryptMessage 加密消息
func (we *WebSocketEncryptor) EncryptMessage(msg []byte) ([]byte, error) {
	if !we.enabled {
		return msg, nil
	}
	if we.cm == nil {
		return nil, errors.New("websocket: 未配置设备加密密钥")
	}

	encryptedBytes, err := we.cm.EncryptBytes(msg)
	if err != nil {
		return nil, err
	}

	return encryptedBytes, nil
}

// DecryptMessage 解密消息
func (we *WebSocketEncryptor) DecryptMessage(encryptedData []byte) ([]byte, error) {
	if !we.enabled {
		return encryptedData, nil
	}
	if we.cm == nil {
		return nil, errors.New("websocket: 未配置设备加密密钥")
	}

	decrypted, err := we.cm.DecryptBytes(encryptedData)
	if err != nil {
		return nil, err
	}

	return decrypted, nil
}

// CreateHandshakeResponse 创建握手响应
func (we *WebSocketEncryptor) CreateHandshakeResponse() (HandshakeResp, error) {
	resp := HandshakeResp{
		Type:              "handshake",
		EncryptionEnabled: we.enabled,
	}

	if we.enabled {
		// 生成服务器nonce用于验证
		serverNonceBytes := make([]byte, 12)
		if _, err := rand.Read(serverNonceBytes); err != nil {
			return resp, err
		}
		resp.ServerNonce = base64.StdEncoding.EncodeToString(serverNonceBytes)
	}

	return resp, nil
}

// ProcessHandshake 处理客户端握手
func (we *WebSocketEncryptor) ProcessHandshake(data []byte) error {
	var req HandshakeReq
	if err := json.Unmarshal(data, &req); err != nil {
		return errors.New("invalid handshake format")
	}

	if req.Type != "handshake" {
		return errors.New("expected handshake message")
	}

	// 加密模式验证
	if we.enabled && !req.Encryption {
		return errors.New("server requires encryption, client does not support it")
	}

	we.ready = true
	return nil
}

// IsReady 加密通道是否就绪
func (we *WebSocketEncryptor) IsReady() bool {
	return we.ready
}
