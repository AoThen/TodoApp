# tailnet/ — tsnet-android（嵌入式 Tailscale）

Android 端 Tailnet 集成的原生库源码（vendored，来自 Median 项目的 fork，含 exit node/
QueryDNS/ListRoutes 等扩展 API）。Go bridge 经 gomobile 生成 AAR，供 `android/` 模块
以本地文件依赖引入。

## 构建 AAR

CI 现场编译（`.github/actions/build-tsnet-aar`，见下）。本地构建需：

- Go 1.27+（版本以 `tsnet-android/go/go.mod` 为准）
- Android NDK（CI 固定 `ndk;28.0.13004108`）
- gomobile/gobind（`make gomobile-install` 自动安装固定版本）

```bash
make -C tailnet/tsnet-android aar-debug
# 产物: tailnet/tsnet-android/out/tsnetbridge-debug.aar（arm64-v8a + x86_64 双 ABI）
```

Gradle 侧默认引用该文件；也可 `-PTAILNET_AAR=/path/to/xxx.aar` 覆盖
（`android/build.gradle.kts` 的 `preBuild` 钩子会在缺失时报错并提示上述命令）。

产物 `out/` 与 `*.aar/*.so` 已被 .gitignore 排除，不入库。

## CI

- `app.yml` build job：composite action 生成 AAR → 构建 debug APK 并断言含双 ABI 的
  `libgojni.so`
- `app.yml` release job：复用同一 composite action（AAR 按 tailnet 源码哈希缓存，
  与 build job 共享，未命中才现场编译）→ 构建 release APK
- `ci.yml`：`tsnet-test` job 跑 Go 单测 + Android 交叉编译 smoke；`android-test`
  单测 job 经 composite action 构建 AAR
- `android-e2e.yml`：`connected-test` 经 composite action（其 setup-go 同时供根模块
  go build 使用，Go 1.27 向下兼容根模块 go 1.26 指令）

## Go API 速查（`tsnetbridge` 包，gomobile 生成 Java 类 `tsnetbridge.Tsnetbridge`）

节点生命周期：`Configure / SetCallbacks / Start / Stop / Status`；
数据面：`Dial / StartSocks5 / StartHTTPProxyOn / OpenLocalForward / OpenUDP`；
网络自愈：`SetAndroidNetworkInterfaces / SetWatcherInterval`；
能力开关：`SetAcceptRoutes`（共享子网路由）、`SetProxyOriginToken`（本地代理令牌门禁）；
状态查询：`GetLoginURL`（keyless 网页批准链接）、`ListRoutes`（共享子网 CIDR，
代理目标白名单依赖它缓存）、`ConnectionInfo`（在线 peer 的直连/中继状态，
JSON 含 `selfIPs` 与各 peer 的 `direct`/`relay`/`routes`）。

单元测试：`make -C tailnet/tsnet-android test`；交叉编译 smoke：`make verify-android`。
