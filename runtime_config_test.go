package main

import (
	"strconv"
	"testing"
	"time"
)

func TestRuntimeConfigApplyHotUpdates(t *testing.T) {
	origAttempts, origWindow, origLockout := rtConfig.Values()
	t.Cleanup(func() {
		rtConfig.Apply(map[string]string{
			"max_login_attempts":           strconv.Itoa(origAttempts),
			"login_attempt_window_minutes": strconv.Itoa(int(origWindow / time.Minute)),
			"lockout_duration_minutes":     strconv.Itoa(int(origLockout / time.Minute)),
		})
	})

	rtConfig.Apply(map[string]string{
		"max_login_attempts":           "9",
		"login_attempt_window_minutes": "2",
		"lockout_duration_minutes":     "45",
		"unknown_key":                  "1",
		"max_login_attempts_bad":       "0",
	})

	attempts, window, lockout := rtConfig.Values()
	if attempts != 9 {
		t.Errorf("max_login_attempts 热更新未生效: %d", attempts)
	}
	if window != 2*time.Minute {
		t.Errorf("login_attempt_window 热更新未生效: %s", window)
	}
	if lockout != 45*time.Minute {
		t.Errorf("lockout_duration 热更新未生效: %s", lockout)
	}

	// 非法值与未知键不得破坏既有运行值
	rtConfig.Apply(map[string]string{
		"max_login_attempts": "abc",
		"login_attempt_window_minutes": "-5",
	})
	attempts, window, lockout = rtConfig.Values()
	if attempts != 9 || window != 2*time.Minute || lockout != 45*time.Minute {
		t.Errorf("非法配置不得改变运行值: attempts=%d window=%s lockout=%s", attempts, window, lockout)
	}
}
