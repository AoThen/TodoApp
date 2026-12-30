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

## 参考目录（不在构建图）

`tsnet-android/android/library/` 下的 Kotlin 是 Median fork 的参考实现，**未被
`android/settings.gradle.kts` include，CI 从不编译**。目录内调用签名可能滞后于
gomobile 实际生成（x/mobile 将 Go int 生成为 Java long，如 `startHTTPProxyOn(String, long): long`）。
接线代码以 app 模块 `com.todoapp.data.tailnet.TailnetBridge`/`TsnetBridge` 为准（经 CI 验证），
勿直接照抄参考目录的调用。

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
状态查询：`GetLoginURL`（keyless 网页批准链接；进入 starting 即由本地 API 捕获，
不再依赖日志文本）、`HasPersistedLogin`（数据目录已有注册身份）、`ListRoutes`（共享子网 CIDR，
代理目标白名单依赖它缓存）、`ConnectionInfo`（在线 peer 的直连/中继状态，
JSON 含 `selfIPs` 与各 peer 的 `direct`/`relay`/`routes`）；
DNS 诊断：`QueryDNS(name, queryType)`（经 tailnet 完整 DNS 链查询，含 split DNS 内网域名；
JSON 含解析出的 `ips` 与 `resolvers`，另附 `bytes`（base64 原始报文）；Android 端接为
设置页"解析诊断"，内网自签名域名的证书信任另由应用层证书 pin 承担）；
预留（App 未消费）：`SetExitNode / ListExitNodes / GetDNSConfig / SetEphemeral`
（exit node 与 DNS 配置查询、临时节点；gomobile 签名为 `void setExitNode(String)` /
`String listExitNodes()` / `String getDNSConfig()` / `void setEphemeral(boolean)`）。

安全：启动 tsnet 时设置 `TS_NO_LOGS_NO_SUPPORT=1` 与 `TS_LOG_TARGET` 黑洞地址，
关闭默认日志上报；本地 HTTP 代理对 CONNECT 也做会话令牌鉴权（Basic 代理凭据），
明文 HTTP 的 origin 令牌在转发前从请求头剥离。

单元测试：`make -C tailnet/tsnet-android test`；交叉编译 smoke：`make verify-android`。
