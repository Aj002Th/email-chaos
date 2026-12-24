# 配置参考

本文档说明 `mail-chaos` 的 YAML 配置：每个字段的作用、默认值、校验规则、热加载行为，以及故障注入和邮件生成语义。可运行示例见仓库根目录的 [`config.example.yaml`](../config.example.yaml)。

## 1. 配置文件的基本规则

- 配置为单个 YAML 文件，默认路径是当前目录下的 `config.yaml`，可用 `-config` 指定。
- 未知字段会被拒绝；校验失败时会尽量一次性汇总所有错误路径，命令退出码为 `2`。
- 未写出的字段继承内置默认值；`defaults` 和 `domains.<domain>.profile` 都是"部分覆盖"，只写需要改的字段即可。
- 时间长度使用 Go duration 字符串，例如 `5s`、`1h`、`500ms`。
- 端口地址格式为 `host:port`，端口范围 `0..65535`（`0` 可用于测试时由系统分配）。
- TLS 的 `cert_file` / `key_file` 路径按**进程当前工作目录**解析，不是相对配置文件所在目录。
- 修改配置后可在运行中通过文件监听自动热加载，也可以用 `mail-chaos validate` 预检、`mail-chaos profile` 查看某个用户的最终生效 Profile。

## 2. 顶层结构与默认值

```yaml
log:    { level: info, format: text }
admin:  { listen_addr: "" }

auth:
  password: ""
  bearer_tokens: []
  oauth:
    enabled: true
    clients: []
    token_ttl: 1h

protocols:
  imap:
    listen_addr: "0.0.0.0:1143"
    implicit_tls_listen_addr: ""
    starttls: true
    tls: { mode: auto }
  ews:
    listen_addr: "0.0.0.0:8443"
    path: "/EWS/Exchange.asmx"
    exchange_version: "Exchange2016"
    tls: { mode: auto }
  graph:
    listen_addr: "0.0.0.0:9443"
    base_path: "/v1.0"
    tls: { mode: auto }

mailbox:
  change_history: 1000

shutdown_timeout: 5s

defaults:          # 默认故障/邮件生成 Profile，详见第 6 节
  ...
domains:           # 按收件人域名覆盖 Profile，可省略
  "example.com":
    profile:
      ...
```

## 3. 日志、管理端与认证

### 3.1 `log`

| 字段 | 类型/取值 | 默认 | 作用 |
|---|---|---|---|
| `level` | `debug` / `info` / `warn` / `error` | `info` | 日志级别；`serve` 可用 `-log-level` 覆盖 |
| `format` | `text` / `json` | `text` | `slog` 输出格式；`serve` 可用 `-log-format` 覆盖 |

日志不会打印密码、Bearer token 或 OAuth access/refresh token；配置摘要和启动日志只包含生效配置/端口/TLS 指纹等非敏感信息。

### 3.2 `admin`

| 字段 | 默认 | 作用 |
|---|---|---|
| `listen_addr` | 空（关闭） | 管理 HTTP 监听地址；非空时启动 `/healthz`、`/metrics`、`/debug/config/effective`。不经过故障注入和限速处理。 |

详见 [`operations.md`](operations.md)。

### 3.3 `auth`

所有协议共用同一份身份配置；用户邮箱会转成小写并去除首尾空白。

| 字段 | 类型/取值 | 默认 | 作用 |
|---|---|---|---|
| `password` | 字符串 | 空字符串 | 共享密码。用于 IMAP `LOGIN` / `AUTH=PLAIN`、EWS Basic/NTLMv2、Graph `password` grant。**空字符串表示任意密码都通过**，只适合本地测试，生产/共享环境请显式设置。 |
| `bearer_tokens` | 列表，每项 `{token, user}` | `[]` | 静态 Bearer/Access token 映射。`token` 非空且匹配时身份为用户邮箱；可用于 EWS/Graph `Authorization: Bearer <token>` 和 IMAP `XOAUTH2`。 |
| `oauth.enabled` | 布尔 | `true` | 是否启用 Graph OAuth token 端点；关闭时所有 grant 返回不支持/错误。 |
| `oauth.clients` | 列表，每项 `{client_id, client_secret, user}` | `[]` | `client_credentials` grant 的客户端凭据；`client_id` 必须非空且去重，`user` 为该客户端换取的邮箱身份。 |
| `oauth.token_ttl` | duration | `1h` | 新签发 OAuth access token 的有效期，必须 `> 0`。refresh token 当前固定有效期 24 小时。 |

说明：

- 静态 `bearer_tokens` 不过期；OAuth 签发 token 在内存中保存并在 `token_ttl` 到期前有效。
- `client_secret`、`token`、`password` 只是配置值，不要提交真实生产密钥到仓库。
- OAuth token 端点的请求/响应格式见 [`protocols.md`](protocols.md#41-鉴权和-oauth-token-端点)。

## 4. 协议监听配置 `protocols`

某个协议/监听字段留空表示不启动该监听；`IMAP` 支持普通 TCP + 可选 STARTTLS 和独立隐式 TLS 两个监听。

### 4.1 `protocols.imap`

| 字段 | 类型/取值 | 默认 | 作用 |
|---|---|---|---|
| `listen_addr` | `host:port` 或空 | `0.0.0.0:1143` | 普通 IMAP 监听地址；空表示不启动。 |
| `implicit_tls_listen_addr` | `host:port` 或空 | 空 | 独立隐式 TLS（直接 TLS，不是 STARTTLS）IMAP 监听地址；空表示不启动。非空时 `tls.mode` 必须是 `auto` 或 `files`，否则启动失败。隐式 TLS 端口不会广告 `STARTTLS`。 |
| `starttls` | 布尔 | `true` | 普通 IMAP 监听的 `STARTTLS` 能力开关。设为 `false` 后连接不广告也不能 `STARTTLS`；隐式 TLS 监听始终不受此项影响。 |
| `tls.mode` | `off` / `auto` / `files` | `auto` | TLS 凭据来源，见 4.4。 |

### 4.2 `protocols.ews`

| 字段 | 类型/取值 | 默认 | 作用 |
|---|---|---|---|
| `listen_addr` | `host:port` 或空 | `0.0.0.0:8443` | EWS HTTP/SOAP 监听地址；空表示不启动。 |
| `path` | 以 `/` 开头的路径 | `/EWS/Exchange.asmx` | SOAP 请求路径；其他路径返回 404。 |
| `exchange_version` | 字符串 | `Exchange2016` | 写入 SOAP `ServerVersionInfo Version="..."` 的值，用于客户端兼容性展示。当前只做协议子集，不按版本分支行为。 |
| `tls.mode` 等 | `TLSConfig` | `{mode: auto}` | 见 4.4。当 `tls.mode != off` 时该监听直接是 HTTPS（隐式 TLS），不是 STARTTLS。 |

### 4.3 `protocols.graph`

| 字段 | 类型/取值 | 默认 | 作用 |
|---|---|---|---|
| `listen_addr` | `host:port` 或空 | `0.0.0.0:9443` | Graph REST 监听地址；空表示不启动。 |
| `base_path` | 以 `/` 开头的路径 | `/v1.0` | API 基础路径前缀，例如 `/v1.0/me/...`。 |
| `tls.mode` 等 | `TLSConfig` | `{mode: auto}` | 见 4.4；`tls.mode != off` 时为直接 HTTPS。 |

### 4.4 `TLSConfig`

| 字段 | 取值 | 默认 | 作用 |
|---|---|---|---|
| `mode` | `off` / `auto` / `files` | `auto` | `off` 关闭 TLS；`auto` 启动时在内存中生成自签证书（包含 `localhost`、主机名、`127.0.0.1`、`::1`）；`files` 加载 `cert_file`/`key_file`。 |
| `cert_file` | 文件路径 | 空 | 仅 `files` 模式使用，路径按进程 cwd 解析；必须与 `key_file` 成对并能被 `tls.LoadX509KeyPair` 加载。 |
| `key_file` | 文件路径 | 空 | 同上，私钥文件。 |

- `auto` 证书每次启动重新生成；启动日志会输出 `tls_fingerprint`，便于客户端测试信任。
- `auto`/`files` 加载失败会在 `validate` 阶段或启动阶段报错（退出码 2/1）。
- 对 EWS/Graph，`tls.mode != off` 是直接 HTTPS；`off` 是明文 HTTP。
- 对 IMAP，普通监听的 TLS 通过 `starttls` + `tls.mode` 控制；`implicit_tls_listen_addr` 是独立直接 TLS 监听。

## 5. 邮箱与进程生命周期

| 字段 | 默认 | 校验 | 作用 |
|---|---|---|---|
| `mailbox.change_history` | `1000` | `>= 1` | 每个用户变更日志保留条数。EWS `SyncState`、Graph delta 游标和流式订阅都依赖它；超出窗口的旧状态返回错误（EWS `ErrorInvalidSyncStateData`，Graph HTTP 410 `SyncStateNotFound`）。热加载会把新值应用到已有用户并裁剪旧日志。 |
| `shutdown_timeout` | `5s` | `> 0` | 收到 `SIGINT`/`SIGTERM` 后优雅关闭的等待上限；超时后强制关闭剩余连接/监听。 |

## 6. Profile：故障注入与邮件生成

Profile 有两类配置位置：

- `defaults`：默认 Profile，也可作为未配置域名用户的 Profile。
- `domains.<domain>.profile`：按邮箱中 `@` 后面的域名覆盖默认 Profile。域名字段会被规范化（小写、去空白），规范化后重复的域名会校验失败；`domains` 可省略。
- 合并规则：对每个已配置域名，`defaults` 作为基线，再按 `profile` 中出现的字段逐项覆盖；未写字段继承 `defaults`。`initial_mail.buckets` 是整列表替换，不会逐项合并。
- 运行 `mail-chaos profile -config config.yaml -user alice@example.com` 可查看合并后的最终 Profile；管理员端点 `/debug/config/effective?domain=example.com` 可查看某域名的最终 Profile（不包含密码/token）。

Profile 的完整结构和默认值：

```yaml
defaults:
  pre_auth_connect:
    reject_rate: 0          # 0..1
    slow_greeting_min_ms: 0
    slow_greeting_max_ms: 0
  connect:
    reject_rate: 0          # 0..1
    slow_greeting_min_ms: 0
    slow_greeting_max_ms: 0
  network:
    reset_rate: 0           # 0..1
    close_rate: 0           # 0..1
    read_hang_min_ms: 0
    read_hang_max_ms: 0
    write_hang_min_ms: 0
    write_hang_max_ms: 0
  command:
    delay_min_ms: 0
    delay_max_ms: 0
    error_rate: 0           # 0..1
  body_transfer:
    bytes_per_sec: 0        # 0 表示不限速
    chunk_min_bytes: 1024
    chunk_max_bytes: 16384
  new_mail:
    rate: 1                 # 封/秒（域名总量目标速率）
    mail_size_min: 2048
    mail_size_max: 65536
    burst_probability: 0    # 0..1
    min_virtual_users: 100
  initial_mail:
    mail_size_min: 1024
    mail_size_max: 40960
    buckets:
      - { min_count: 3000, max_count: 20000, weight: 100 }
```

> **Profile 的选择时机**：`pre_auth_connect` 在 TCP accept 后、认证前触发，此时还不知道用户邮箱，只能使用未指定域名的 `defaults`（`ProfileFor("")`）。认证成功后连接会切换到该用户邮箱域名的 Profile，`connect`、`network`、`command`、`body_transfer` 以及调度器/邮件生成使用对应域名的 Profile。

### 6.1 `pre_auth_connect`（TCP accept 后、任何协议字节前）

| 字段 | 类型/范围 | 作用 |
|---|---|---|
| `reject_rate` | 0..1 | 命中时 Accept 阶段直接关闭 TCP 连接，不发送任何协议字节；不进入 IMAP/EWS/Graph 处理。 |
| `slow_greeting_min_ms` / `slow_greeting_max_ms` | >=0，min<=max | 每条连接首次服务器写出前随机延迟 `[min,max]` 毫秒：IMAP 为发首问候前；EWS/Graph 明文 HTTP 为首个响应写出前，HTTPS 为 TLS 握手首字节前。延迟可被连接关闭/进程退出取消。 |

### 6.2 `connect`（首次认证成功后、写出认证成功响应前）

| 字段 | 类型/范围 | 作用 |
|---|---|---|
| `reject_rate` | 0..1 | 每连接首次认证成功后命中则拒绝连接：IMAP 发 `* BYE injected` 后关闭；EWS/Graph 直接关闭/断开连接。 |
| `slow_greeting_min_ms` / `slow_greeting_max_ms` | >=0，min<=max | 每连接首次认证成功后、写出认证成功对应响应前随机延迟。 |

### 6.3 `network`（认证后的命令/请求及正文分段前）

| 字段 | 类型/范围 | 作用 |
|---|---|---|
| `reset_rate` | 0..1 | 命中时以 `SO_LINGER=0` 触发 TCP RST 并立即关闭连接；优先级高于 `close_rate`。检查点：每条认证后的 IMAP 命令/EWS SOAP 请求/Graph API 请求开始前，以及正文/附件每个写出分段前。 |
| `close_rate` | 0..1 | 命中时正常关闭连接（不发送 RST）；检查点同上。 |
| `read_hang_min_ms` / `read_hang_max_ms` | >=0，min<=max | 每次连接读取前随机延迟（包括协议读取/握手/请求体读取），可被连接关闭、请求取消或进程退出中断。 |
| `write_hang_min_ms` / `write_hang_max_ms` | >=0，min<=max | 每次连接写出前随机延迟，可被取消/关闭中断。 |

`reset_rate` 与 `close_rate` 使用同一批检查点；两者同时命中时 reset 优先。健康的管理端口不经过这些处理。

### 6.4 `command`（认证后的命令/请求执行前）

| 字段 | 类型/范围 | 作用 |
|---|---|---|
| `delay_min_ms` / `delay_max_ms` | >=0，min<=max | 每条认证后 IMAP 命令 / EWS SOAP 请求 / Graph API 请求执行前随机延迟。IMAP LOGIN/AUTHENTICATE、OAuth token 端点、管理端点不计数。 |
| `error_rate` | 0..1 | 命中时不执行实际命令并返回协议对应错误：IMAP tagged `NO [UNAVAILABLE] injected command error`；EWS 返回 SOAP `ErrorServerBusy` 错误响应；Graph 返回 HTTP 429 `{"error":{"code":"TooManyRequests","message":"injected command error"}}` 并带 `Retry-After: 1`。 |

### 6.5 `body_transfer`（正文/附件响应限速）

| 字段 | 类型/范围 | 默认 | 作用 |
|---|---|---|---|
| `bytes_per_sec` | >=0 | `0` | 每个响应独立的限速速率（字节/秒）。`0` 表示不限速；`>0` 时写出每个分段后按 `分段字节数 / bytes_per_sec` 等待。 |
| `chunk_min_bytes` | >=0 | `1024` | 限速写出时每段的最小随机长度（字节）；`bytes_per_sec > 0` 时校验必须 `>0` 且 `<= chunk_max_bytes`。 |
| `chunk_max_bytes` | >=0 | `16384` | 限速写出时每段的最大长度（字节）。`bytes_per_sec = 0` 时允许为 0，分段不生效（整段写出）。 |

- 作用范围：
  - IMAP：`FETCH` 中 BODY / RFC822 类 section（含过滤、PARTIAL、MIME/HEADER/TEXT）的响应写出。
  - EWS：`GetItem`（含正文、附件、MIME）和 `GetAttachment` 的响应体写出；邮件正文/附件/MIME 采用流式 base64/转义，不一次性构造整封大响应。
  - Graph：认证后的 API 响应体（消息、附件、`$value` 等）；`$value`、附件 `$value`、附件 `contentBytes` 采用流式写出。
- 每个响应有自己的令牌桶/等待节奏；每次分段写出前也会检查 `network.reset_rate`/`close_rate` 注入。
- 限速写出按每次 `Write` 调用分段；写尾可能小于 `chunk_min_bytes`，但不会超过 `chunk_max_bytes`。

### 6.6 `new_mail`（运行期新邮件生成）

| 字段 | 类型/范围 | 默认 | 作用 |
|---|---|---|---|
| `rate` | >=0 | `1` | 每个域名的目标总速率（封/秒）；`0` 表示关闭运行期新邮件生成。实际总速率为 `rate × active / max(active, min_virtual_users)`，其中 `active` 是该域名当前活跃用户数。每个活跃用户平均速率约 `rate / max(active, min_virtual_users)`。 |
| `mail_size_min` / `mail_size_max` | >=0，min<=max | `2048` / `65536` | 生成邮件的字节大小范围（包含端点，实际至少 1 字节）。 |
| `burst_probability` | 0..1 | `0` | 一次生成事件命中时，从生成 1 封改为生成 2–10 封。 |
| `min_virtual_users` | >=0 | `100` | 速率公式中的虚拟用户下限：活跃用户数少于它时，总速率按比例降低；每用户速率有上限/下限约束。 |

调度器说明：

- "活跃用户"来自：已认证且保持连接的 IMAP 会话（每会话占用，按唯一用户计数），以及最近 30 秒内访问过 EWS/Graph 的已认证用户（每次 HTTP 请求刷新 30 秒 TTL）。
- 调度器每 10ms tick 一次，按指数分布采样下一次到期时间；`rate=0` 或无活跃用户不生成邮件。
- 生成的邮件投递到随机活跃用户的 `INBOX`（在活跃用户中均匀选择），分配新 UID，日期为当前时间，触发变更日志（IMAP `IDLE`、EWS `GetEvents`、Graph delta 都能观察到）。
- 运行期生成邮件不改变已创建用户的初始邮件数量。

### 6.7 `initial_mail`（用户首次创建时的初始邮箱）

| 字段 | 类型/范围 | 默认 | 作用 |
|---|---|---|---|
| `mail_size_min` / `mail_size_max` | >=0，min<=max | `1024` / `40960` | 初始邮件大小范围（字节，包含端点；实际生成至少 1 字节）。 |
| `buckets` | 非空列表，每项 `{min_count, max_count, weight}` | `[{3000, 20000, 100}]` | 初始 `INBOX` 邮件数量的加权区间。`min_count <= max_count`，均 >=0；`weight > 0`。按权重抽取一个 bucket，再在该区间内均匀抽取数量。 |

初始邮箱行为：

- 用户首次通过任一协议访问时才按需创建（`GetOrCreate`），不会在启动时预建所有可能域名用户。
- 初始邮件只生成在 `INBOX`，其他标准文件夹（Sent/Drafts/Junk/Trash）初始为空；标准文件夹始终存在。
- 初始邮件日期在用户创建前 730 天内、按 UID 升序单调不减；大小、正文、附件变体由用户邮箱、文件夹和 UID 的确定性种子生成，重启后同一配置/用户可复现相同内容。
- 初始邮件采用稀疏表示：不逐封分配完整对象，正文/附件按需生成；初始数量在用户创建时确定，已有用户的初始数量不因热加载重新抽取。
- 可通过 `APPEND`/协议写操作、移动、删除等改变邮箱，变更会进入 Journal 并通知三协议。

## 7. 按域名覆盖示例

```yaml
defaults:
  new_mail: { rate: 0 }
  network: { reset_rate: 0 }
  body_transfer:
    bytes_per_sec: 0

domains:
  "slow.example.com":
    profile:
      network:
        reset_rate: 0.05
      command:
        delay_min_ms: 200
        delay_max_ms: 800
        error_rate: 0.1
      body_transfer:
        bytes_per_sec: 32768
        chunk_min_bytes: 1024
        chunk_max_bytes: 8192

  "noisy.example.com":
    profile:
      new_mail:
        rate: 20
        burst_probability: 0.2
        min_virtual_users: 1
```

`slow.example.com` 的用户认证后触发 reset/延迟/错误/正文限速；`noisy.example.com` 的用户认证后按更高频率生成新邮件。未列出的域名使用 `defaults`。

## 8. 校验规则速查

`mail-chaos validate` 或启动时会检查：

- `log.level`、`log.format` 必须是允许枚举；`auth.oauth.token_ttl > 0`；`oauth.clients[].client_id` 非空且不重复。
- `admin.listen_addr`、各协议 `listen_addr`、`implicit_tls_listen_addr` 非空时必须是合法 `host:port`。
- `protocols.ews.path`、`protocols.graph.base_path` 必须以 `/` 开头。
- `tls.mode` 必须是 `off`/`auto`/`files`；`files` 模式必须有 `cert_file`/`key_file` 且能加载。
- `mailbox.change_history >= 1`；`shutdown_timeout > 0`。
- Profile 中所有概率 `*_rate`/`burst_probability` 必须在 `[0,1]`；所有 `*_min_ms`/`*_max_ms`、`mail_size_*` 必须非负且 `min <= max`。
- `body_transfer.bytes_per_sec > 0` 时 `chunk_min_bytes > 0` 且 `chunk_min_bytes <= chunk_max_bytes`；`bytes_per_sec = 0` 时允许 chunk 为 0。
- `initial_mail.buckets` 不能为空；每个 bucket `min_count/max_count >= 0`、`min_count <= max_count`、`weight > 0`。
- `new_mail.rate >= 0`、`min_virtual_users >= 0`。
- 域名为空或规范化后重复会报错。

## 9. 热加载行为

默认每秒轮询配置文件（`config.Watch`）；内容哈希变化时重新解析校验，成功则原子替换，失败保留旧配置并记录错误日志。热加载不会重启监听。

**启动期固定字段**（变更会被忽略并在日志中 warn）：

- `protocols.imap.listen_addr`、`protocols.imap.implicit_tls_listen_addr`、`protocols.imap.starttls`、`protocols.imap.tls`
- `protocols.ews.listen_addr`、`protocols.ews.tls`
- `protocols.graph.listen_addr`、`protocols.graph.tls`
- `admin.listen_addr`

**可热加载字段**：

- `auth` 密码/静态 token/OAuth client/`token_ttl`
- `mailbox.change_history`（同步到已有用户 Journal 并裁剪窗口）
- `defaults` 与 `domains` 的 Profile（故障注入、限速、new_mail、initial_mail 参数）
- `protocols.ews.path`、`protocols.ews.exchange_version`、`protocols.graph.base_path`（后续请求按新值匹配/返回）
- `shutdown_timeout`

注意：

- `log.level` / `log.format` 的变更不会重建已启动进程的 logger，需重启生效。
- 已经签发的 OAuth access/refresh token 不会因热加载撤销；已建立的 TCP 连接不会因监听地址变更而迁移。
- TLS 端口/监听重启需要重启进程。
