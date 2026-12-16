将 TLS 证书放在本目录：
  cert.pem - 全链证书（服务器证书 + 中间 CA）
  key.pem  - 私钥

未放置证书时 nginx 无法以 生产部署（`with-nginx` profile） 启动（443 段强依赖证书文件）。
