package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"

	"golang.org/x/crypto/hkdf"
)

// DeviceKeyWrapInfoPrefix 设备密钥包装 HKDF 上下文前缀（三端必须一致）
const DeviceKeyWrapInfoPrefix = "todoapp/device-key-v2"

// PairingConfigWrapInfoPrefix 配对时下发的内网配置（控制面地址 + AuthKey）
// 信封包装 HKDF 上下文前缀（服务端与 Android 端必须一致）。与设备密钥使用
// 不同前缀派生不同 KEK，避免同一对临时密钥下的密文被跨用途替换。
const PairingConfigWrapInfoPrefix = "todoapp/pairing-config-v1"

// maxPairingConfigPlaintext 限制配对配置明文大小，防止异常输入放大内存占用
const maxPairingConfigPlaintext = 4096

func concatBytes(parts ...[]byte) []byte {
	total := 0
	for _, p := range parts {
		total += len(p)
	}
	out := make([]byte, 0, total)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// ParsePublicKeySPKI 解析 base64(SPKI DER) 为 ECDH P-256 公钥
func ParsePublicKeySPKI(pubB64 string) (*ecdh.PublicKey, error) {
	der, err := base64.StdEncoding.DecodeString(pubB64)
	if err != nil {
		return nil, errors.New("客户端公钥格式无效")
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, errors.New("客户端公钥格式无效")
	}
	ec, ok := parsed.(*ecdsa.PublicKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, errors.New("客户端公钥必须是 P-256")
	}
	return ec.ECDH()
}

func deriveWrapKey(prefix string, shared []byte, clientDER, serverDER []byte, deviceID string) ([]byte, error) {
	saltHash := sha256.Sum256(concatBytes(clientDER, serverDER))
	info := []byte(prefix + "|" + deviceID)
	kek := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, shared, saltHash[:], info), kek); err != nil {
		return nil, err
	}
	return kek, nil
}

func wrapAAD(clientDER, serverDER []byte, deviceID, pairingKey string) []byte {
	return concatBytes(clientDER, serverDER, []byte(deviceID), []byte(pairingKey))
}

// wrapWithClientKey 用客户端临时公钥包装任意明文：生成一次性服务端 P-256 密钥，
// 与之做 ECDH 派生 KEK 后 AES-256-GCM 加密；AAD 绑定双方公钥、deviceID 与配对码。
func wrapWithClientKey(prefix, clientPubB64 string, plaintext []byte, deviceID, pairingKey string) (wrappedB64, serverPubB64, nonceB64 string, err error) {
	clientPub, err := ParsePublicKeySPKI(clientPubB64)
	if err != nil {
		return "", "", "", err
	}
	clientDER, err := base64.StdEncoding.DecodeString(clientPubB64)
	if err != nil {
		return "", "", "", errors.New("客户端公钥格式无效")
	}

	serverPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	serverPrivECDH, err := serverPriv.ECDH()
	if err != nil {
		return "", "", "", err
	}
	shared, err := serverPrivECDH.ECDH(clientPub)
	if err != nil {
		return "", "", "", err
	}
	serverDER, err := x509.MarshalPKIXPublicKey(&serverPriv.PublicKey)
	if err != nil {
		return "", "", "", err
	}

	kek, err := deriveWrapKey(prefix, shared, clientDER, serverDER, deviceID)
	if err != nil {
		return "", "", "", err
	}

	block, err := aes.NewCipher(kek)
	if err != nil {
		return "", "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", "", "", err
	}
	ciphertext := gcm.Seal(nil, nonce, plaintext, wrapAAD(clientDER, serverDER, deviceID, pairingKey))

	return base64.StdEncoding.EncodeToString(ciphertext),
		base64.StdEncoding.EncodeToString(serverDER),
		base64.StdEncoding.EncodeToString(nonce), nil
}

// unwrapWithClientKey 客户端侧解包通用明文（供测试与跨端校验使用）。
func unwrapWithClientKey(prefix string, clientPriv *ecdh.PrivateKey, clientPubDER []byte, serverPubB64, wrappedB64, nonceB64, deviceID, pairingKey string) ([]byte, error) {
	serverPub, err := ParsePublicKeySPKI(serverPubB64)
	if err != nil {
		return nil, err
	}
	serverDER, err := base64.StdEncoding.DecodeString(serverPubB64)
	if err != nil {
		return nil, errors.New("服务端公钥格式无效")
	}
	shared, err := clientPriv.ECDH(serverPub)
	if err != nil {
		return nil, err
	}
	kek, err := deriveWrapKey(prefix, shared, clientPubDER, serverDER, deviceID)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce, err := base64.StdEncoding.DecodeString(nonceB64)
	if err != nil || len(nonce) != gcm.NonceSize() {
		return nil, errors.New("nonce 无效")
	}
	ciphertext, err := base64.StdEncoding.DecodeString(wrappedB64)
	if err != nil {
		return nil, errors.New("密文无效")
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, wrapAAD(clientPubDER, serverDER, deviceID, pairingKey))
	if err != nil {
		return nil, err
	}
	return plaintext, nil
}

// WrapDeviceKey 用客户端公钥包装设备密钥。
// 返回 wrapped（base64 密文）、serverPublicKey（base64 SPKI）、nonce（base64）。
func WrapDeviceKey(clientPubB64, deviceKeyHex, deviceID, pairingKey string) (wrappedB64, serverPubB64, nonceB64 string, err error) {
	deviceKey, err := hex.DecodeString(deviceKeyHex)
	if err != nil || len(deviceKey) != 32 {
		return "", "", "", errors.New("设备密钥无效")
	}
	return wrapWithClientKey(DeviceKeyWrapInfoPrefix, clientPubB64, deviceKey, deviceID, pairingKey)
}

// UnwrapDeviceKey 客户端侧解包（供测试与跨端校验使用）。
// clientPriv 为客户端临时私钥，clientPubDER 为其 SPKI DER。
func UnwrapDeviceKey(clientPriv *ecdh.PrivateKey, clientPubDER []byte, serverPubB64, wrappedB64, nonceB64, deviceID, pairingKey string) (string, error) {
	plaintext, err := unwrapWithClientKey(DeviceKeyWrapInfoPrefix, clientPriv, clientPubDER, serverPubB64, wrappedB64, nonceB64, deviceID, pairingKey)
	if err != nil {
		return "", err
	}
	if len(plaintext) != 32 {
		return "", errors.New("设备密钥长度无效")
	}
	return hex.EncodeToString(plaintext), nil
}

// WrapPairingConfig 用客户端临时公钥包装配对下发的内网配置（JSON 明文）。
// 使用独立 HKDF 前缀与设备密钥隔离，AAD 同样绑定配对码与 deviceID。
func WrapPairingConfig(clientPubB64, plaintext, deviceID, pairingKey string) (wrappedB64, serverPubB64, nonceB64 string, err error) {
	if len(plaintext) == 0 || len(plaintext) > maxPairingConfigPlaintext {
		return "", "", "", errors.New("内网配置长度无效")
	}
	return wrapWithClientKey(PairingConfigWrapInfoPrefix, clientPubB64, []byte(plaintext), deviceID, pairingKey)
}

// UnwrapPairingConfig 客户端侧解包内网配置（供测试与跨端校验使用）。
func UnwrapPairingConfig(clientPriv *ecdh.PrivateKey, clientPubDER []byte, serverPubB64, wrappedB64, nonceB64, deviceID, pairingKey string) (string, error) {
	plaintext, err := unwrapWithClientKey(PairingConfigWrapInfoPrefix, clientPriv, clientPubDER, serverPubB64, wrappedB64, nonceB64, deviceID, pairingKey)
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}

// SealWithKEK 用服务端 KEK 封装设备密钥入库（AAD 绑定 device_id 防行间替换）
func SealWithKEK(kek []byte, deviceKeyHex, deviceID string) (string, error) {
	if len(kek) != 32 {
		return "", errors.New("KEK 必须为 32 字节")
	}
	plaintext, err := hex.DecodeString(deviceKeyHex)
	if err != nil || len(plaintext) != 32 {
		return "", errors.New("设备密钥无效")
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, plaintext, []byte(deviceID))
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// OpenWithKEK 解封入库的设备密钥
func OpenWithKEK(kek []byte, sealedB64, deviceID string) (string, error) {
	if len(kek) != 32 {
		return "", errors.New("KEK 必须为 32 字节")
	}
	raw, err := base64.StdEncoding.DecodeString(sealedB64)
	if err != nil {
		return "", errors.New("设备密钥密文无效")
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonceSize := gcm.NonceSize()
	if len(raw) < nonceSize {
		return "", errors.New("设备密钥密文过短")
	}
	nonce, ciphertext := raw[:nonceSize], raw[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, []byte(deviceID))
	if err != nil {
		return "", err
	}
	if len(plaintext) != 32 {
		return "", errors.New("设备密钥长度无效")
	}
	return hex.EncodeToString(plaintext), nil
}
