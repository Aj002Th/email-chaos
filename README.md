# mail-chaos

[![CI](https://github.com/Aj002Th/email-chaos/actions/workflows/ci.yml/badge.svg)](https://github.com/Aj002Th/email-chaos/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Aj002Th/email-chaos)](https://github.com/Aj002Th/email-chaos/releases)

内存态邮件服务端模拟器（Go），用于邮件迁移/代收拉取链路的稳定性与故障测试，同时提供 **IMAP、EWS、Graph** 三种协议接口。进程退出后邮箱数据清空，邮件正文/附件按需确定性生成。

## 文档导航

- [配置参考](docs/configuration.md)：每个配置字段的作用、默认值、校验、Profile 合并、故障注入/限速/邮件生成语义与热加载
- [协议支持与客户端接入](docs/protocols.md)：IMAP/EWS/Graph 支持的命令/接口、认证、请求响应示例、兼容性与已知边界
- [运行、CLI 与管理端](docs/operations.md)：CLI、启动关闭、管理端点与 Prometheus 指标、日志和排查
- [测试说明](docs/testing.md)：分层测试、E2E/fuzz/bench、覆盖率与已知测试缺口

## 快速开始

```sh
make build
./mail-chaos validate -config config.example.yaml
./mail-chaos serve -config config.example.yaml
```

或：

```sh
go run . serve -config config.yaml
make test        # go test ./...
make race        # go test -race ./...
make vet
```

预编译二进制可在 [Releases](https://github.com/Aj002Th/email-chaos/releases) 下载；标签 `v*.*.*` 推送后由 GitHub Actions 自动运行测试、交叉编译 Linux/macOS/Windows 归档并生成 `checksums.txt`。

## CLI

```text
mail-chaos [serve]    -config config.yaml [-log-level ...] [-log-format ...]
mail-chaos validate   -config config.yaml
mail-chaos profile    -config config.yaml -user alice@example.com
mail-chaos version
```

退出码与完整参数说明见 [`docs/operations.md`](docs/operations.md)。

## 配置

YAML 配置严格校验未知字段并聚合报告全部错误；支持 `defaults` + `domains.<domain>.profile` 深度合并和运行时热加载（监听地址/TLS 等启动期固定字段变更会被忽略并告警）。最小示例：

```yaml
log: { level: info, format: text }
admin: { listen_addr: "127.0.0.1:9090" }
auth:
  password: "secret"
  bearer_tokens:
    - { token: "alice-token", user: "alice@example.com" }
protocols:
  imap: { listen_addr: "0.0.0.0:1143", starttls: true, tls: { mode: auto } }
  ews: { listen_addr: "0.0.0.0:8443", path: "/EWS/Exchange.asmx", exchange_version: "Exchange2016", tls: { mode: auto } }
  graph: { listen_addr: "0.0.0.0:9443", base_path: "/v1.0", tls: { mode: auto } }
```

完整字段说明、默认值、按域名覆盖与故障注入语义见 [`docs/configuration.md`](docs/configuration.md)；可运行示例见 [`config.example.yaml`](config.example.yaml)。

故障注入包含 pre-auth/connect 拒绝、慢问候、网络 reset/close、读写挂起、命令延迟/错误、正文限速分段、初始/新增邮件与按域名覆盖。支持的协议子集和客户端接入说明见 [`docs/protocols.md`](docs/protocols.md)。

## 协议与存储

- IMAP：外部依赖 `github.com/emersion/go-imap/v2`（上游）；支持登录/PLAIN/XOAUTH2、STARTTLS/隐式 TLS、目录/文件夹操作、SEARCH、FETCH（section/PARTIAL/BODYSTRUCTURE）、STORE、COPY、MOVE、UIDPLUS、EXPUNGE、IDLE 推送。`ID`（RFC 2971）暂不支持，收到会返回 `BAD`。
- EWS：SOAP 1.1/1.2，Basic/Bearer/NTLMv2，GetFolder/FindFolder/GetItem/FindItem/GetAttachment/SyncFolderItems/SyncFolderHierarchy/Subscribe/GetEvents 及常用文件夹/邮件写操作。
- Graph：v1.0 风格 REST/OData，Bearer/OAuth 令牌端点、mailFolders、messages、`$value`、attachments、delta、`$batch`、move/PATCH/DELETE。
- 共享内存邮箱内核：初始邮件稀疏存储，正文/附件按需生成；变更日志与事件通知驱动三协议同步。

## 管理端口

`admin.listen_addr` 非空时提供只读 HTTP 接口（不经过故障注入/限速）：

- `GET /healthz`
- `GET /metrics`（Prometheus 文本格式）
- `GET /debug/config/effective?domain=example.com`（不含密码/令牌）

响应格式、Prometheus 指标和排查说明见 [`docs/operations.md`](docs/operations.md)。

## 测试

- `make test` / `make race` / `make vet`
- `make test-e2e`：真实二进制黑盒测试
- `make test-fuzz`：模糊测试目标短跑
- `make test-bench` / `make coverage`

各层实际覆盖内容、运行方式和已知缺口见 [`docs/testing.md`](docs/testing.md)。

## 许可证

本项目采用 [MIT License](LICENSE)。

## 非目标与限制

- 不真实发信到外部 SMTP，不持久化邮箱；不模拟日历/联系人/任务/共享邮箱/Exchange 管理命令。
- 不接入真实 Azure AD/OAuth2 外部授权，不实现 SAML/WS-Security；NTLM 仅 NTLMv2。
- 不做面向公网的生产级安全加固；定位于内网/测试环境。

完整协议兼容边界见 [`docs/protocols.md`](docs/protocols.md)。
