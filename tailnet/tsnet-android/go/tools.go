//go:build tools

// tools.go 把构建工具 gomobile/gobind（golang.org/x/mobile）钉为模块依赖：
// `gomobile bind` 要求当前 go.mod 含 x/mobile（缺失即报 "missing golang.org/x/mobile
// dependency" 终止 AAR 构建），而包代码并不 import 它，go mod tidy 会将其清除。
// 版本与 Makefile 的 GOMOBILE_VERSION 保持一致（CI 的 make gomobile-install 按此安装）。
package main

import (
	_ "golang.org/x/mobile/cmd/gobind"
	_ "golang.org/x/mobile/cmd/gomobile"
)
