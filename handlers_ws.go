package main

import (
	"errors"
	"log"
	"net/http"
)

import (
	"todoapp/internal/crypto"
	"todoapp/internal/db"
	"todoapp/internal/websocket"
)

func handleWebSocket(w http.ResponseWriter, r *http.Request, wsHub *websocket.Hub, enforceWSEncryption bool) {
	// URL 零凭证：token/device_id/encryption 全部随首条明文握手消息送达，
	// 浏览器/原生客户端均无法也不得把令牌放进 URL 或自定义头（会进访问日志/代理）
	if !wsHub.Acquire() {
		http.Error(w, "实时连接已达容量上限", http.StatusServiceUnavailable)
		return
	}
	defer wsHub.Release()
	conn, err := websocket.Upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("WebSocket upgrade failed: %v", err)
		return
	}

	client := websocket.NewClient(wsHub, conn)
	client.SetEnforceEncryption(enforceWSEncryption)
	// 设备密钥解析器：与 HTTP 加密中间件同一语义——按 (用户, 设备) 取 KEK 封装密钥并解封，
	// 任何一环失败即 fail-closed（拒绝握手，绝不降级明文）
	client.SetDeviceKeyResolver(func(userID int, deviceID string) (*crypto.CryptoManager, error) {
		sealed, found, err := db.GetDeviceEncryptionKeySealed(userID, deviceID)
		if err != nil {
			log.Printf("查询设备密钥失败: %v", err)
			return nil, errors.New("设备加密密钥不可用")
		}
		if !found {
			return nil, errors.New("设备未配对或已撤销")
		}
		keyHex, err := crypto.OpenWithKEK(deviceKEK, sealed, deviceID)
		if err != nil {
			log.Printf("解封设备密钥失败: %v", err)
			return nil, errors.New("设备加密密钥不可用")
		}
		return crypto.NewManagerFromHex(keyHex)
	})

	// 启动读写循环；令牌鉴权在首条握手消息内完成（超时/失败即断开）
	client.Serve()
}
