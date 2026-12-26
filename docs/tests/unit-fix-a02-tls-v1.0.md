# A-02 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` A-02（仍然全链路明文 HTTP）
> 分支：`fix/a02-tls` · 基线：`ea2346b`

## 改动

- 三进程各自独立的 TLS 环境变量：`ESB_PROXY_TLS_CERT`/`ESB_PROXY_TLS_KEY`、`ESB_ADMIN_TLS_CERT`/`ESB_ADMIN_TLS_KEY`、`ESB_WEB_TLS_CERT`/`ESB_WEB_TLS_KEY`。
- 配齐 cert + key 时调用 `ListenAndServeTLS`，`tls.Config{MinVersion: tls.VersionTLS12}`；仅配一边直接报错并拒绝启动；均未配置时保持明文 `ListenAndServe`（零破坏性）。
- `cmd/esb-proxy/tls.go`（新增）提供 proxy 的 TLS 装配与 `listenAndServe`；`cmd/esb-proxy/main.go` 仅在末尾监听处接入，未触碰 `noopAuditRepo` 与 auditRepo 初始化区。
- `cmd/esb-admin/main.go`、`cmd/esb-web/main.go` 内置同构 TLS 装配；`ESB_ADMIN_ADDR` 默认值由 `:8081` 收敛为 `127.0.0.1:8081`（`esb-web` 反代本就指向 `127.0.0.1:8081`），proxy/web 监听地址不变。

## 单元测试

| 文件 / 用例 | 预期 | 结果 |
|---|---|---|
| `cmd/esb-proxy/tls_test.go` `TestProxyTLSSettingsFromEnv` | 空→明文；单边→报错；配齐→`MinVersion=TLS1.2` | PASS |
| `cmd/esb-proxy/tls_test.go` `TestProxyListenAndServeTLSAndPlaintextFallback` | 自签证书真 TLS 握手 ≥ TLS1.2、HTTP 返回 `tls-ok`；TLS1.0 握手被拒；无证书时明文 `plain-ok` | PASS |
| `cmd/esb-admin/main_test.go` `TestAdminDefaultAddrIsLoopbackOnly` | 默认 `127.0.0.1:8081`，显式覆盖生效 | PASS |
| `cmd/esb-admin/main_test.go` `TestAdminTLSSettingsFromEnv` | 空/单边/配齐三态与 `MinVersion=TLS1.2` | PASS |
| `cmd/esb-web/tls_test.go` `TestWebTLSSettingsFromEnv` | 空/单边/配齐三态与 `MinVersion=TLS1.2` | PASS |

## 验证命令与结果

```
gofmt -l "D:/Development Project/GO/OpenESB-r2-a"        # 空
go -C "D:/Development Project/GO/OpenESB-r2-a" test -count=1 ./...  # 18 包全绿
go -C "D:/Development Project/GO/OpenESB-r2-a" vet ./...           # 通过
go -C "D:/Development Project/GO/OpenESB-r2-a" build ./...         # 通过
```
