# 运行、CLI 与管理端

本文档说明 `mail-chaos` 的启动方式、命令行参数、生命周期、管理端口、指标与常见排查。配置字段见 [`configuration.md`](configuration.md)，协议能力见 [`protocols.md`](protocols.md)。

## 1. CLI

```text
mail-chaos [serve]    -config config.yaml [-log-level debug|info|warn|error] [-log-format text|json]
mail-chaos validate   -config config.yaml
mail-chaos profile    -config config.yaml -user alice@example.com
mail-chaos version
```

- 默认子命令是 `serve`；不写子命令时直接运行等同于 `serve`。
- `-config` 默认 `config.yaml`。
- 退出码：
  - `0`：正常退出 / 校验成功 / 用法正确；
  - `1`：运行期错误；
  - `2`：配置错误、用法错误或未知子命令。
- `serve` 的 `-log-level` / `-log-format` 会覆盖配置中的 `log.*`；validate/profile 只做离线解析校验。

### 1.1 `validate`

解析 YAML、合并默认值/域名覆盖并执行完整校验；错误会汇总所有字段路径。成功示例：

```sh
$ ./mail-chaos validate -config config.example.yaml
valid config: log=info/text imap=0.0.0.0:1143 ews=0.0.0.0:8443 graph=0.0.0.0:9443
```

失败时打印 `invalid config:` 列表并返回退出码 2。不要把含真实密码/token 的输出示例贴到公开位置。

### 1.2 `profile`

查看某个邮箱域名最终合并后的 Profile（YAML），用于确认 faults/限速/邮件生成参数：

```sh
./mail-chaos profile -config config.yaml -user alice@example.com
```

`-user` 必须包含 `@`，取最后一个 `@` 后的域名；未配置的域名返回 `defaults`。输出不包含密码或 token。

### 1.3 `version`

```sh
./mail-chaos version
# mail-chaos <version>
```

当前源码默认版本是 `dev`，打包时可通过构建注入替换常量。

## 2. 启动与关闭流程

`serve` 启动时按顺序：

1. 读取并校验配置；解析失败退出码 2，不监听端口。
2. 建立共享内存邮箱 Store、身份服务、调度器。
3. 按配置启动非空监听：
   - IMAP 普通端口（+ `STARTTLS` 能力，如果启用）
   - IMAP 隐式 TLS 端口（独立直接 TLS，不广告 STARTTLS）
   - EWS 端口（`tls.mode != off` 时直接 HTTPS）
   - Graph 端口（同上）
   - 可选 admin 端口（不经过故障注入/限速）
   - TLS `auto` 模式在启动时生成自签证书，日志输出 `tls_fingerprint`
4. 启动 `new_mail` 调度器和配置文件热加载轮询（约每秒检查一次）。
5. 等待 `SIGINT` / `SIGTERM` 或监听错误。

关闭时：

- 取消调度器/配置监听上下文；
- 对活动的 HTTP 连接执行 `Close`（触发 `ConnState` 清理连接计数并断开）；
- 关闭 HTTP 服务、IMAP 服务与所有监听；
- 等待 `shutdown_timeout`（默认 5s）后结束；正在被故障注入 hang/慢速正文拖住的连接会被取消并关闭。

`serve` 收到信号后正常退出码为 0；如果启动端口失败/运行期监听错误则为 1。若启动过程中某个监听失败，会清理已启动的监听/服务后退出，不会留下半启动状态。

## 3. 管理端口

配置 `admin.listen_addr` 非空时启用只读 HTTP 服务：

```sh
curl http://127.0.0.1:9090/healthz
curl http://127.0.0.1:9090/metrics
curl 'http://127.0.0.1:9090/debug/config/effective?domain=example.com'
```

| 端点 | 返回 |
|---|---|
| `GET /healthz` | HTTP 200，`text/plain` 内容 `ok\n`。 |
| `GET /metrics` | Prometheus 文本格式指标（见下表），只读。 |
| `GET /debug/config/effective?domain=<域名>` | 该域名最终生效的 Profile YAML；不含 `auth.password`、Bearer token、OAuth client secret 等认证信息；`domain` 为空显示 `defaults`。 |

管理端口不参与故障注入和正文限速，不受网络 profile 影响。

### 3.1 Prometheus 指标

| 指标 | 类型 | 标签 | 含义 |
|---|---|---|---|
| `mailchaos_active_connections` | gauge | `protocol` (`imap`/`ews`/`graph`) | 当前活跃连接数；HTTP 由连接状态变化维护，IMAP 在会话创建/关闭时维护。 |
| `mailchaos_commands_total` | counter | `protocol`, `result` | 已处理命令/API 请求数；`result` 如 `ok`、`error`、`injected_error`。 |
| `mailchaos_fault_injections_total` | counter | `protocol`, `kind` | 故障命中次数；`kind` 如 `pre_auth_reject`、`connect_reject`、`reset`、`close`、`command_error`。 |
| `mailchaos_generated_mails_total` | counter | `domain` | 调度器为新邮件成功生成并投递的封数。 |
| `mailchaos_users` | gauge | — | 已创建的内存用户数。 |
| `mailchaos_messages` | gauge | `mailbox_type` | 各类文件夹中当前邮件数（`inbox`、`sent`、`drafts`、`junk`、`trash`、`custom`）；按协议写操作/移动/删除实时增减。 |

说明：`mailchaos_commands_total` 只统计进入适配器处理后的结果；OAuth token 端点和管理端点不在其中。HTTP 连接计数按 TCP 连接而非请求数（keep-alive 连接保持计数直到关闭）。

## 4. 日志

- 使用 Go `slog` 结构化日志；`log.format: text` 或 `json`。
- 启动日志包含 `starting mail-chaos`、各监听地址（`protocol`、`addr`）、TLS 指纹（`tls_fingerprint`）。
- 配置热加载失败记录 `config reload failed` 及解析/校验错误；启动期固定字段被修改时记录 `config reload ignored startup-fixed field` 警告。
- 日志与 `/debug/config/effective` 不输出密码、Bearer token、OAuth secret、access/refresh token；但 `validate` 的错误本身可能包含用户配置的路径/域名，请自行注意日志访问权限。

## 5. 运行时细节与排查

| 现象 | 可能原因 / 排查 |
|---|---|
| 启动退出码 2 | 配置解析/校验错误：先运行 `mail-chaos validate -config ...` 看全部错误路径。 |
| 端口绑定失败退出码 1 | 地址被占用或权限不足；检查协议 `listen_addr`/`admin.listen_addr`。 |
| 隐式 TLS 启动报错 | `implicit_tls_listen_addr` 非空但 `protocols.imap.tls.mode` 为 `off`；改为 `auto` 或 `files`。 |
| TLS 模式 `files` 报错 | `cert_file`/`key_file` 路径按进程 cwd 解析，需成对且证书可加载。 |
| 认证 401/NO | 检查 `auth.password`（空密码会允许任意密码）、`-user` 邮箱规范化、静态 `bearer_tokens`、OAuth `token_ttl`/客户端凭据；EWS NTLM 每次请求都需携带授权头。 |
| IMAP 发送 `ID` 返回 `BAD` | 当前上游实现不支持 `ID`，且不广告该能力；客户端通常可继续运行。 |
| Graph 查询返回 400 | 检查 `$filter` 字段/操作符、`$orderby` 字段、`$select` 字段、`$top` 范围、delta 不能用 `$skip`；错误体 `code=InvalidRequest`。 |
| Graph delta 返回 410 | 上次 `deltaLink` 已超出 `mailbox.change_history` 窗口：增大 `change_history` 或重新做初始 delta。 |
| 运行期没有新邮件 | 检查目标域名 Profile 的 `new_mail.rate > 0`；必须有活跃用户（IMAP 已认证连接，或最近 30 秒内访问过 EWS/Graph 的已认证用户）；检查 `min_virtual_users` 与 `burst_probability`。 |
| 请求很慢/超时 | 检查是否命中 `command.delay_*`、`pre_auth_connect.slow_greeting_*`、`connect.slow_greeting_*`、`network.read/write_hang_*` 或 `body_transfer.bytes_per_sec`；用 `/debug/config/effective?domain=...` 或 `mail-chaos profile` 确认最终 Profile。 |
| 连接被重置/关闭 | 检查 `network.reset_rate`/`close_rate`、`pre_auth_connect.reject_rate`、`connect.reject_rate`；查看 `/metrics` 的 fault counter。 |
| 修改配置不生效 | 确认修改的是运行中进程的 `-config` 文件；监听地址/TLS/`starttls`/admin 地址属于启动期固定字段，热加载忽略并 warn，需要重启。`log.*` 也要重启才切换 logger 设置。 |
| EWS 响应字段比预期多 | `ItemShape`/`FolderShape` 当前返回完整字段超集，不按请求裁剪；见 [`protocols.md`](protocols.md#33-ews-边界与已知限制)。 |
| 监控里连接数未回落 | 正常情况下连接关闭/`Shutdown` 会回收；排查客户端是否保持长连接/IDLE/DELAYED 流（EWS `GetEvents` 长连接在超时/断开后清理）。 |

## 6. 测试与开发命令

```sh
make build             # CGO_ENABLED=0 构建 ./mail-chaos
make test              # go test -race ./...
make vet               # go vet ./...
make test-e2e          # 构建二进制并运行 tests/e2e
make test-e2e-race     # 使用 -race 二进制运行 E2E
make test-fuzz         # 3 个 fuzz 目标各跑 5s
make test-bench        # messagegen 基准 + 分配
make coverage          # 生成 coverage.out 并打印函数/总覆盖尾部
make check             # test + vet + test-e2e + 私有依赖扫描
make clean             # 删除构建产物和 coverage.out
```

更多测试分层、覆盖内容和缺口见 [`testing.md`](testing.md)。

## 7. 部署注意

- 所有邮箱数据仅在内存中，重启即清空；本服务不写磁盘持久化。
- 项目定位为内网/测试模拟器：默认示例 `auto` 自签证书、空密码、静态 token 都是测试便利；不要直接暴露到公网或用于真实邮件投递。
- 真实验证前可先 `validate`、启动后检查 `/healthz` 与 `/metrics`，再用实际客户端调用支持的协议子集；故障注入联调时先用确定性 `0/1` Profile 验证，再切回概率值。

## 8. CI、发布与自动打包

### 8.1 GitHub Actions

- `.github/workflows/ci.yml`：push 到 `master`、PR、手动触发时运行。步骤：
  - `gofmt` 格式检查
  - `make check`（`go test -race ./...`、`go vet ./...`、`make test-e2e`、私有依赖扫描）
  - `make test-fuzz`（3 个 fuzz 目标各 5s）
  - `make test-bench`
- `.github/workflows/release.yml`：推送 `v*.*.*` 标签时触发。先在 Ubuntu 上运行 `make check`，通过后：
  - 用 `scripts/build-release.sh <tag>` 交叉编译 `linux/amd64`、`linux/arm64`、`darwin/amd64`、`darwin/arm64`、`windows/amd64`，生成 `.tar.gz` / `.zip` 和 `checksums.txt`
  - 用原生 Linux 归档做 `mail-chaos version` 冒烟检查（期望输出 `mail-chaos <tag>`）
  - 通过 `gh release create` 创建 GitHub Release 并上传全部归档和校验和；若 Release 已存在则 `gh release upload --clobber` 更新资产

### 8.2 本地预览发布包

```sh
make build VERSION=v0.0.1
./mail-chaos version
make release VERSION=v0.0.1   # 或 ./scripts/build-release.sh v0.0.1；输出到 dist/
```

归档命名：`mail-chaos_<version>_<os>_<arch>.tar.gz`（Windows 为 `.zip`），包内含可执行文件、`README.md`、`config.example.yaml` 和 `docs/*.md`。

### 8.3 发布新版本流程

```sh
git tag -a v0.0.1 -m "mail-chaos v0.0.1"
git push origin v0.0.1
```

推送标签后等待 Release workflow 完成，检查 GitHub Releases 中的归档、`checksums.txt` 与自动生成的 release notes。需要本地核对校验和时可运行：

```sh
cd dist
sha256sum -c checksums.txt
```
