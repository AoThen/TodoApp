package main

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"todoapp/internal/config"
)

// runtimeConfig 登录防护类运行期配置：初始值来自环境变量；
// 管理面板写 system_config 后经 Apply 热更新（单实例部署前提下进程内即生效），
// 重启后由 main 从数据库读回，保证改动跨重启保留。
type runtimeConfig struct {
	mu                 sync.RWMutex
	maxLoginAttempts   int
	loginAttemptWindow time.Duration
	lockoutDuration    time.Duration
}

var rtConfig = &runtimeConfig{
	maxLoginAttempts:   config.EnvInt("MAX_LOGIN_ATTEMPTS", 5),
	loginAttemptWindow: config.EnvDuration("LOGIN_ATTEMPT_WINDOW", 15*time.Minute),
	lockoutDuration:    config.EnvDuration("LOCKOUT_DURATION", 30*time.Minute),
}

// Values 返回当前登录防护运行配置
func (c *runtimeConfig) Values() (maxAttempts int, window, lockout time.Duration) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.maxLoginAttempts, c.loginAttemptWindow, c.lockoutDuration
}

// Apply 应用管理面板的单条配置变更：仅三个可热更新键生效，且值必须为正整数
// （分钟数）。未知键与非法值静默忽略，避免管理面板误操作破坏进程内运行值。
func (c *runtimeConfig) Apply(values map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, raw := range values {
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n <= 0 {
			continue
		}
		switch key {
		case "max_login_attempts":
			c.maxLoginAttempts = n
		case "login_attempt_window_minutes":
			c.loginAttemptWindow = time.Duration(n) * time.Minute
		case "lockout_duration_minutes":
			c.lockoutDuration = time.Duration(n) * time.Minute
		}
	}
}
