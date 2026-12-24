# 测试说明

这份文档说明当前仓库里测试**实际覆盖了什么、怎么运行、失败怎么看、哪些还没覆盖**。原则：
- 所有测试只依赖 Go 工具链和本机回环网络，不访问外网、不需要真实邮箱账号。
- 故障测试只用概率 `0` 或 `1` 做确定性断言；时间和并发测试用轮询截止、`-race` 和明确下界，不靠固定 sleep。
- 每层测试各自独立：单元测试直接测试包，协议测试使用独立客户端或原始 TCP/XML/JSON，E2E 只通过编译后的二进制和网络交互，不 import `internal/` 实现。

## 快速命令

```sh
go test ./...                    # 全部单元 + 进程内协议/集成/内存测试（不含 E2E）
make test                        # go test -race ./...
make vet
make test-e2e                    # 编译真实二进制，跑 tests/e2e（需要构建环境，约 4s）
make test-e2e-race               # 用 -race 构建二进制跑 E2E
make test-fuzz                   # 三个 fuzz 目标各跑 5s（种子语料平时随 go test 执行）
make test-bench                  # messagegen 基准 + -benchmem（当前唯一 benchmark）
make coverage                    # 生成 coverage.out，打印各函数覆盖率尾部
make check                       # test + vet + test-e2e + 私有依赖扫描
```

常用定向命令：

```sh
go test ./internal/imap -run 'TestIMAPWorkflow|TestIMAPFetchPeekPartialSearch' -v
go test ./internal/ews -run 'TestEWS' -v
go test ./internal/graph -run 'TestGraphDelta' -v
go test ./internal/server -run 'TestCrossProtocolConsistency|TestInProcessFaultMatrix' -v
go test ./internal/messagegen -run 'TestStreamingReadChunksAllocs' -v
go test ./... -count=1             # 禁用测试缓存，排查偶发失败时用
```

## 测试分层与文件对应

### 1. 单元测试（`internal/*/*_test.go`、`main_test.go`）

| 包 | 测试文件 | 覆盖内容 |
|---|---|---|
| `internal/config` | `config_test.go`, `store_test.go` | 默认值、域深合并、buckets 替换、未知字段拒绝、校验错误聚合、重复域/重复 OAuth client、files TLS 校验、热加载成功/非法回滚/启动期固定字段保留、Watch 轮询重载 |
| `internal/changes` | `journal_test.go` | 序号单调递增、`Since`/`SinceSeq` 窗口边界与快照、裁剪、`SetLimit`、慢订阅者丢弃与取消、并发 Append/Subscribe |
| `internal/messagegen` | `messagegen_test.go`, `memory_test.go`, `bench_test.go`, `fuzz_test.go` | 精确字节数（1B–1MB）、确定性、三种 MIME 变体、附件、Envelope/Preview、ReaderAt/chunk、`ParseRaw` roundtrip、fuzz 解析、流式读分配断言、Benchmark |
| `internal/mailbox` | `mailbox_test.go`, `review_test.go` | 邮箱规范化、标准文件夹映射、初始邮件稀疏存储与确定性、flags 稀疏覆盖与原子 Add/Clear、版本、文件夹 CRUD、Append/Move/Copy/Delete/Expunge、UIDNext 不复用、Journal 事件（含 Moved 的 OldMessageID）、ID 不截断、热加载 change_history 应用到已有用户、无逐封对象断言 |
| `internal/identity` | `identity_test.go` | 共用密码、空密码、静态 Bearer、用户名 hint、OAuth client_credentials/password/refresh/过期、NTLMv2 验证与篡改/错误密码/NTLMv1 拒绝 |
| `internal/scheduler` | `scheduler_test.go`, `review_test.go` | 速率公式、活跃用户去重、Tick 生成、突发 2–10、无活跃不产生、HTTP Touch 活跃 TTL 过期、Run 取消退出 |
| `internal/fault` | `fault_test.go`, `review_test.go` | pre-auth 拒绝 0 字节、慢问候下界、hang 取消、BeforeCommand 0/1 矩阵与 reset 优先、正文零速率单次写、限速/分段/故障、分段边界（不超 chunk_max）、TLS 底层 TCP 解包、ResponseWriter 限速包装、指标计数 |
| `internal/tlsutil` | `tlsutil_test.go` | auto 自签证书 SAN/指纹/真实握手、off、files 加载与缺失报错 |
| `internal/metrics` | `metrics_test.go` | Prometheus 输出名称/标签、gauge/counter、nil receiver 安全 |
| `internal/imap` | `session_test.go`, `fetch_test.go`, `review_test.go` | 真实回环 listener + `go-imap/v2` 客户端；登录/列表/选择/STATUS、文件夹/APPEND/STORE/COPY/MOVE/EXPUNGE、不广告 ID 能力并验证 ID 返回 BAD、PLAIN、STARTTLS、PEEK/Partial/SEARCH/UID SEARCH、IDLE 推送、HEADER.FIELDS 根/子部分过滤、EXAMINE 禁止 STORE/EXPUNGE/MOVE、COPY/MOVE 目标 UIDVALIDITY、同邮箱 MOVE 拒绝、body 限速、command error 注入 |
| `internal/ews` | `ews_test.go`, `sync_test.go`, `fuzz_test.go`, `review_test.go` | `httptest` + 手写 SOAP 1.1/1.2 请求；Basic/Bearer、GetFolder/FindFolder/GetItem/FindItem/GetAttachment（正文/MIME/附件流式 base64 写出）、SyncFolderHierarchy/SyncFolderItems（初始分页、过期状态、移动 tombstone 旧 ItemId）、Create/Update/Move/Copy/Delete 与文件夹写操作、逐项错误、头部注入拒绝、Subscribe/GetEvents 新邮件流式事件与订阅归属、And/Or 过滤、SOAP XML fuzz |
| `internal/graph` | `graph_test.go`, `delta_test.go`, `fuzz_test.go`, `review_test.go` | OAuth 令牌端点与鉴权错误、文件夹 CRUD/childFolders、消息列表/详情/`$value`、`$filter/$select/$top/$skip/$count/$orderby`、附件列表/内容（contentBytes 流式写出）/`$value`、batch 与 20 上限、delta 初始/增量分页/游标作用域/`$filter`/410 过期/@removed 旧 ID、文件夹与附件路径绑定校验、bodyPreview、头部注入与 8MB 请求上限 413、PATCH/DELETE/move、filter parser fuzz |
| `internal/server` | `server_test.go`, `integration_test.go`, `review_test.go` | 三协议同时启动/实际地址、admin healthz/metrics/生效配置脱敏、关闭监听与挂起连接、隐式 TLS 不广告 STARTTLS 且可登录、Start 中途失败清理可重启、跨协议 MIME 字节一致与状态互通（IMAP/EWS/Graph）、进程内 command.error_rate/pre-auth 拒绝故障矩阵、HTTP 请求保活调度器、EWS/Graph 响应 body_transfer 限速 |
| 根包 `main` | `main_test.go` | `version`、未知命令退出 2、`validate`/`profile` 输出与坏配置退出 2、日志不泄露密码 |

### 2. 黑盒 E2E（`tests/e2e/e2e_test.go`，`//go:build e2e`）

E2E 通过 `go build` 编译真实 `mail-chaos` 二进制，写临时 YAML 配置，用空闲端口启动 `serve` 子进程，轮询 admin `/healthz` 就绪后，用独立客户端走真实网络访问；测试结束清理子进程。支持 `MAIL_CHAOS_BIN=/path/to/binary` 复用 `-race` 二进制。

当前 5 个场景：
- `TestE2ESmokeAllProtocols`：三协议 + admin 真实进程；IMAP 登录/选择/FETCH、Graph Bearer 列表与 `$value`、EWS Basic GetFolder；同一封邮件 IMAP 与 Graph 字节一致；进程无 panic；优雅停止退出码 0。
- `TestE2ECLIAgreement`：真实二进制的 `version`、`validate` 合法/非法配置退出码与错误路径、`profile`、坏配置 `serve` 退出 2、未知命令退出 2。
- `TestE2EHotReload`：运行中改 `command.error_rate` 生效到已有连接；写非法配置后旧配置继续拦截；等待用轮询而非固定 sleep。
- `TestE2EGracefulShutdown`：配置 5s read hang、建立连接后 SIGTERM，进程在 shutdown 超时附近退出 0，端口关闭。
- `TestE2EAdminMetricsAndNoSecrets`：`/metrics` 指标、`/debug/config/effective` 返回 profile 且不包含密码明文、进程日志不泄露密码。

E2E 不覆盖完整 EWS/Graph 流式/同步矩阵；这些目前由 `internal/ews`、`internal/graph`、`internal/server` 的进程内测试覆盖。

### 3. Fuzz 与基准

- Fuzz：`FuzzMessagegenParseRaw`、`FuzzGraphFilter`、`FuzzEWSSOAPAction`。种子语料在 `go test ./...` 中自动执行；`make test-fuzz` 每个目标跑 5s。当前没有 IMAP 命令解析 fuzz（ID 不支持返回 BAD、坏命令由普通测试覆盖）。
- Benchmark：`BenchmarkMessageRead` 只测 `messagegen` 32KB 分块读取（约 0.6 GB/s、0 allocs/op 级别，取决于机器）。`TestStreamingReadChunksAllocs` 断言分块读不产生随消息大小增长的分配；`internal/mailbox.TestInitialMailboxSparseStorage` 通过内部结构断言 2 万封初始邮件不逐封分配元数据（不是正式 benchmark）。

## 覆盖率现状与缺口

`go test ./... -cover` 的当前结果（会随改动波动）：
- 较高：`metrics` 100%、`changes` ~92%、`messagegen` ~92%、`scheduler` ~87%、`identity` ~85%、`tlsutil` ~82%、`mailbox` ~80%、`config` ~77%、`server` ~77%、`graph` ~76%、`imap` ~68%、`ews` ~67%
- 偏低：`internal/fault` ~55%、`main` ~55%（`serve` 的信号/运行路径主要在 E2E 子进程覆盖，不计入包覆盖率）

明确还没充分测的部分：TLS `files` 模式的完整服务启动、EWS NTLM 原始握手/GetEvents 超时心跳的自动化集成、IMAP 大多数错误分支（BAD/NO）、EWS/Graph 超大附件 JSON/base64 的端到端内存上限、EWS 响应 shape/排序字段的完整 fidelity、`serve` 的 flag 覆盖与 SIGINT（目前 E2E 用 SIGTERM）。修这些时应按分层补测试，不要用放宽断言的 sleep 掩盖。

## 手动真实客户端 smoke（可选）

```sh
make build
./mail-chaos validate -config config.example.yaml
./mail-chaos serve -config config.example.yaml
```

- 浏览器打开 `http://127.0.0.1:9090/healthz`、`/metrics`、`/debug/config/effective?domain=example.com`
- IMAP：Thunderbird / `openssl s_client` 连接示例端口（1143，STARTTLS 或默认 TLS 配置按配置）
- Graph：`curl -H "Authorization: Bearer <token>" http://127.0.0.1:9443/v1.0/me/mailFolders`
- EWS：向 `http://127.0.0.1:8443/EWS/Exchange.asmx` 发 SOAP `GetFolder`（Basic 或 Bearer）

真实客户端测试不进自动门禁。
