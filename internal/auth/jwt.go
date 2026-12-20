package auth

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

var jwtSecret []byte

func init() {
	// Preserve issue order when new credentials are signed in the same second as a reset.
	jwt.TimePrecision = time.Microsecond

	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		log.Fatal("错误: 必须设置 JWT_SECRET 环境变量")
	}

	// 验证最小长度
	if len(secret) < 32 {
		log.Fatal("错误: JWT_SECRET 至少需要 32 个字符")
	}

	jwtSecret = []byte(secret)
}

type Claims struct {
	UserID    string `json:"sub"`
	Email     string `json:"email"`
	TokenType string `json:"token_type"`
	jwt.RegisteredClaims
}

// GenerateAccessToken creates a short-lived access token (JWT)
func GenerateAccessToken(userID, email string, duration time.Duration) (string, error) {
	jti, err := randomJTI()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	claims := &Claims{
		UserID:    userID,
		Email:     email,
		TokenType: "access",
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(duration)),
			Subject:   userID,
			ID:        jti,
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(jwtSecret)
}

// GenerateRefreshToken creates a long-lived refresh token (JWT)
func GenerateRefreshToken(userID string, duration time.Duration) (string, error) {
	jti, err := randomJTI()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	claims := &Claims{
		UserID:    userID,
		Email:     "",
		TokenType: "refresh",
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(duration)),
			Subject:   userID,
			ID:        jti,
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(jwtSecret)
}

// randomJTI 生成随机 token ID，保证 refresh token 唯一且不可预测。
// 随机源失败直接返回错误，不降级为可预测的时间戳（JTI 参与令牌唯一性/审计）
func randomJTI() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("生成令牌 ID 失败: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// ValidateToken validates a JWT and returns claims if valid
func ValidateToken(tokenStr string) (*Claims, error) {
	// 5s 偏移容忍：多机/容器时钟轻微漂移时避免误拒仍有效的令牌；
	// leeway 同时放宽已过期令牌的判定，不宜过大
	token, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("unexpected signing method")
		}
		return jwtSecret, nil
	}, jwt.WithLeeway(5*time.Second))
	if err != nil {
		return nil, err
	}
	if claims, ok := token.Claims.(*Claims); ok && token.Valid {
		return claims, nil
	}
	return nil, errors.New("invalid token")
}
