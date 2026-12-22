# 邮件模拟测试服务端（mail-chaos）设计文档

- 日期：2026-12-22
- 状态：待评审
- 定位：用 Go 完全重写的内存态邮件服务端模拟器，用于邮件迁移/代收拉取链路的稳定性与故障测试
- 参考：初版 `imapsvr`（仅作能力参考，不复用代码）、`Aj002Th/email-chaos` 的 `feature/imap-chaos` 分支（仅作行为与文档风格参考）

## 1. 目标与范围

### 1.1 目标

1. 单一 Go 二进制、无外部服务依赖、内存态运行，进程退出即清空数据。
2. 同时支持 **IMAP、EWS、Graph** 三种协议，覆盖迁移/代收拉取的完整主链路：登录认证、目录发现、搜索与过滤、增量同步、拉取正文与附件、标记状态，以及客户端兼容所需的常见写操作。
3. 保留并改进初版最受认可的配置驱动故障注入能力：全局默认 + 按域名覆盖、热加载、连接/网络/命令/正文限速/存量邮件/新增邮件等维度。
4. 消除初版不足：移除私有依赖 `ksogit.kingsoft.net/kgo/ews`；补齐 EWS 接口与认证；新增 Graph；补齐 IMAP 写命令和扩展；支持常用真实认证方式与 TLS。
5. 性能满足中等压测规模：数百并发连接、数百到数千用户、每用户万封级存量；正文与附件按需确定性生成并流式输出，内存占用不随正文大小增长。
6. 易用：YAML 配置严格校验、示例配置、清晰 CLI、可选只读管理端口（健康检查/Prometheus 指标/生效配置查看）。

### 1.2 明确不做（非目标）

- 不真实发信到外部 SMTP；不持久化邮箱数据。
- 不模拟日历、联系人、任务、共享邮箱、规则、Exchange 管理命令。
- 不接入真实 Azure AD / OAuth2 外部授权；不实现 SAML、WS-Security；NTLM 仅支持 NTLMv2。
- 不实现旧版 Outlook REST API、未列出的 IMAP 扩展（如 CONDSTORE/QRESYNC/COMPRESS）、未列出的 EWS 操作。
- 不承诺面向公网的生产级安全加固。

## 2. 总体架构

### 2.1 方案

采用「共享邮箱内核 + 三协议适配器 + 分层故障注入」：

- `core` 内核统一管理用户、文件夹、邮件元数据与变更日志、按需邮件生成器、新邮件调度器和变更事件。
- IMAP/EWS/Graph 是协议适配器，只做协议解析、认证、查询/写入映射；三者共享同一份邮箱状态与变更事件。
- 故障注入分两层：连接/HTTP 中间件处理连接拒绝、慢握手、RST/关闭、读写挂起、命令延迟、正文限速；协议适配器把注入错误翻译为各协议规范形式。
- 存储全在内存：内核不依赖任何协议包；无私有依赖，仅使用 Go 标准库与开源库。

### 2.2 目录划分

```
.                             # 根 package main：CLI 入口 serve / validate / profile / version
internal/config/              # YAML schema、默认值、深层合并、校验、热加载 Store
internal/identity/            # 用户自动创建、密码/Bearer token 解析与签发、NTLMv2
internal/mailbox/             # 用户、文件夹、邮件元数据、标记、移动/复制/删除、搜索分页
internal/changes/             # 变更日志、订阅中心（供 IMAP IDLE / EWS 流式 / Graph delta）
internal/messagegen/          # 确定性 RFC5322+MIME 生成器（按需流式读取）
internal/scheduler/           # new_mail 生成器（按域名/用户速率、突发）
internal/fault/               # 故障策略求值、概率/延迟、连接包装、限速 writer、协议错误映射辅助
internal/imap/                # go-imap/v2 imapserver Session 实现
internal/ews/                 # SOAP 1.1/1.2 服务端、认证、Exchange 操作与流式事件
internal/graph/               # Microsoft Graph mail v1.0 风格 REST、OData 查询、delta、batch
internal/server/              # 监听器生命周期、热加载、优雅关闭、可选管理端口
internal/tlsutil/             # 自签证书生成、加载、SHA-256 指纹输出
internal/metrics/             # 共享 Prometheus 指标计数器
third_party/go-imap/          # 本地最小补丁 fork（支持 ID 命令）
tests/e2e/                    # 黑盒 E2E（独立客户端，仅网络访问）
```

### 2.3 依赖选型

| 用途 | 选型 | 说明 |
|---|---|---|
| IMAP 协议服务端 | `github.com/emersion/go-imap/v2`（锁定版本，当前 v2.0.0-beta.8） | 使用 `imapserver`，Session 全量实现；`ID` 命令需本地最小补丁 fork（保留原开源许可与补丁测试），升级库时保留补丁 |
| MIME/头部解析与生成 | `github.com/emersion/go-message`、`net/mail` | 解析/构建 RFC 5322 与 MIME |
| NTLMv2 校验 | `golang.org/x/crypto/md4` + 标准库 `crypto/hmac`、`crypto/md5` | 手写服务端校验，不引入私有或重型依赖 |
| 配置 | `gopkg.in/yaml.v3` | 严格未知字段校验、YAML 解析 |
| EWS | 手写 XML 类型 + `encoding/xml` | 无成熟开源 Go EWS 服务端库，按微软 schema 实现所需子集 |
| Graph | 标准库 `net/http` + `encoding/json` | 手写 DTO 与 OData 解析 |
| 限速 | `golang.org/x/time/rate` | 每个正文响应独立令牌桶 |
| 日志 | 标准库 `log/slog` | text/json |
| 测试 | 标准库 `testing`、`net/http/httptest`、真实回环 TCP | 见第 8 节 |

## 3. 邮箱内核数据模型

### 3.1 身份与用户

- 邮箱地址统一规范化为小写，作为唯一身份。
- 用户首次成功认证时自动创建，按其域名解析生效 Profile。
- 用户保存：邮箱地址、域名、确定性种子、文件夹集合、单调递增变更序号、订阅信息。
- 认证中心统一输出 `Identity{Email}`，所有协议认证入口共用：
  - 共用密码校验：`auth.password` 为空时任意密码通过；非空时所有用户共用该密码（常量时间比较）。
  - Bearer 令牌解析：来自配置的静态映射或内置 OAuth2 令牌端点签发。
  - NTLMv2 校验：密码非空时用共用密码校验；密码为空时接受任意 NTLMv2 认证包并从中提取用户名。
- 令牌解析规则：令牌映射到唯一用户；协议中同时声明用户名时，两者必须一致（不区分大小写），否则认证失败。

### 3.2 文件夹

- 字段：稳定不透明 ID、名称、父文件夹、内置类型（`inbox`/`sent`/`drafts`/`junk`/`trash`/`custom`）、特殊用途标记、UIDValidity、UIDNext、条目集合。
- 默认 5 个标准文件夹，跨协议按类型映射：

| 类型 | IMAP 名称与属性 | EWS 名称 | Graph displayName / wellKnownFolderName |
|---|---|---|---|
| inbox | `INBOX`、`\Inbox` | Inbox | Inbox / `inbox` |
| sent | `Sent`、`\Sent` | Sent Items | Sent Items / `sentitems` |
| drafts | `Drafts`、`\Drafts` | Drafts | Drafts / `drafts` |
| junk | `Junk`、`\Junk` | Junk Email | Junk Email / `junkemail` |
| trash | `Trash`、`\Trash` | Deleted Items | Deleted Items / `deleteditems` |

- 自定义文件夹通过任一协议创建/重命名/删除后，名称与层级在另外两个协议中立即可见。
- IMAP 层级分隔符为 `/`，支持父子文件夹；EWS/Graph 同步体现父子关系。
- 协议解析标准文件夹时同时接受上表名称与对应 well-known 类型（不区分大小写）。

### 3.3 邮件

- 逻辑上每条邮件具有：用户内不可变消息 ID（uint64 递增）、所在文件夹与 UID、标记（Seen/Answered/Flagged/Draft/Deleted）、InternalDate、大小、确定性种子、版本号（EWS ChangeKey 与 Graph ETag 来源）；物理上按 3.3 后半段与 3.4 节所述紧凑/按需表示。
- 协议对外 ID（IMAP UID、EWS ItemId、Graph message id）均为不透明值，可在本协议内解码定位邮件；标记更新不改变消息 ID，但递增版本号/ChangeKey。移动/复制到另一文件夹时目标文件夹分配新 UID，消息内容保持一致。
- 存量邮件采用紧凑表示：按桶抽中的存量封数在用户创建时确定一次；每封存量邮件的种子、大小、日期由（用户种子、文件夹、UID）确定性推导，不逐封分配对象；只有被修改的标记或删除操作写稀疏覆盖层。
- 运行中新增邮件和通过协议写入（IMAP APPEND、EWS CreateItem/UpdateItem、Graph 创建草稿等）的邮件进入紧凑追加切片；通过协议写入的邮件保存客户端提供的原始字节，这是唯一正文驻留内存的例外；生成邮件的正文/附件从不驻留内存。

### 3.4 邮件生成器（messagegen）

- 输入：用户种子、消息种子、目标大小、日期、地址/主题相关元数据；输出可随机访问的确定性字节流与结构信息。
- 同一封邮件通过任意协议、任意次数读取得到完全一致的字节；实际生成的总字节数严格等于对外声明的消息大小。
- 生成结构按种子确定性选择以下变体之一：
  1. 纯文本 `text/plain`；
  2. `multipart/alternative`（`text/plain` + `text/html`）；
  3. `multipart/mixed`（正文 + 至少一个确定性附件）。
- 头部包含合法的 `Date`（与 InternalDate 一致）、`Message-ID`、`From`、`To`、`Subject`（内容由种子变化）；发件人/收件人使用对应用户域名与本地部分。
- 大小控制：先生成头部与 MIME 分区骨架，再按需要在文本部分填充确定性可打印内容，使总大小精确落在 `[mail_size_min, mail_size_max]` 内的抽取目标值。
- 生成器同时提供元数据视图，供三种协议直接使用而不必每次解析整封邮件：Envelope 字段、BODYSTRUCTURE 分区树、各分区的偏移/长度、文本/HTML 内容流、附件列表（文件名、Content-Type、大小）与附件字节流、正文预览、总大小。
- 支持按 IMAP section/partial 读取任意区间、读取整封 MIME、读取附件字节流；所有读取均为流式，内存占用与消息大小无关。
- 存量邮件日期：均匀分布在用户创建时刻之前的 730 天内，且按 UID 升序日期单调不减；新邮件日期为产生时刻。存量邮件大小在 `[initial_mail.mail_size_min, initial_mail.mail_size_max]` 内均匀抽取；新邮件大小在 `[new_mail.mail_size_min, new_mail.mail_size_max]` 内均匀抽取。

### 3.5 存量与新增邮件

- `initial_mail`：用户首次创建时按 `buckets` 权重抽取一个桶，再在 `[min_count, max_count]` 内均匀抽取存量封数；全部投递到 INBOX；每个桶的权重必须 > 0，至少一个桶。
- `new_mail`：
  - `rate` 为域名目标速率（封/秒）。设某域名当前活跃（已登录且未断开）用户数为 `active`，则域名实际总速率 = `rate × active / max(active, min_virtual_users)`；等价地，每个活跃用户平均速率为 `rate / max(active, min_virtual_users)`。
  - 调度器按上述速率产生 tick，每个 tick 在活跃用户中均匀选一个收件人，向其 INBOX 投递 1 封新邮件并递增 UID。
  - 每个 tick 以 `burst_probability` 概率转为突发：该 tick 连续产生 2 到 10 封（均匀抽取）邮件，每封独立均匀选择活跃收件人，全部投递到 INBOX。
  - 新邮件 UID 递增、InternalDate 为当前时间，并触发变更事件；无活跃用户或 `rate <= 0` 时不产生邮件。

### 3.6 变更与同步

- 每个用户维护一条有序变更日志，记录：邮件新增、标记/内容更新、移动、删除、文件夹增删改。
- 变更条目包含单调递增的变更序号与协议所需的快照信息；日志按用户保留最近 `mailbox.change_history` 条（默认 1000）。
- 各协议消费方式：
  - IMAP：SELECT 后的 `NOOP`/`IDLE` 推送新邮件与删除提示；重连/重新 SELECT 时以邮箱当前状态与 UIDVALIDITY 为准。
  - EWS：`SyncFolderHierarchy`/`SyncFolderItems` 的 SyncState 编码变更序号与文件夹信息；`GetEvents` 通过订阅中心实时推送新邮件事件；SyncState 超出窗口返回 `ErrorInvalidSyncStateData`。
  - Graph：delta 游标编码变更序号；返回 `@odata.nextLink` 分页与 `@odata.deltaLink` 增量链接；游标超出窗口返回 HTTP 410，错误码 `SyncStateNotFound`。
- 订阅中心按（用户、连接/订阅）维护订阅：IMAP IDLE、EWS 流式订阅断开时自动清理；事件通道有界，慢消费者允许丢弃事件并由后续同步/快照纠偏（邮件增删状态不丢失）。

## 4. 协议设计

### 4.1 IMAP

- 实现方式：`go-imap/v2` 的 `imapserver`，完整实现 `Session`、`SessionNamespace`、`SessionMove`、`SessionSASL` 等接口。
- 监听与加密：
  - `listen_addr` 明文端口；当 `starttls: true` 且存在证书时广告并支持 `STARTTLS`。
  - `implicit_tls_listen_addr` 非空时额外启动隐式 TLS 端口。
- 认证：`LOGIN`、`AUTHENTICATE PLAIN`、`AUTHENTICATE XOAUTH2`（支持 SASL-IR）。XOAUTH2 解析 `user=...\x01auth=Bearer token\x01\x01`，用统一令牌解析器映射用户并校验 user 一致。
- 能力（只广告实际实现并通过测试的项，不广告 IMAP4rev2）：`IMAP4rev1`、`STARTTLS`、`AUTH=PLAIN`、`AUTH=XOAUTH2`、`SASL-IR`、`LITERAL+`、`IDLE`、`NAMESPACE`、`MOVE`、`UIDPLUS`、`SPECIAL-USE`、`UNSELECT`、`ID`；库强制附带且经测试验证的 `ENABLE`、`UTF8=ACCEPT`。
- 命令与语义：
  - `CAPABILITY`、`NOOP`、`LOGOUT`、`LOGIN`、`AUTHENTICATE`、`STARTTLS`、`ENABLE`、`NAMESPACE`、`ID`、`IDLE`、`UNSELECT`。
  - `SELECT`/`EXAMINE`：`EXAMINE` 只读（完成码 `READ-ONLY`），`SELECT` 读写；返回 FLAGS、PERMANENTFLAGS、UIDVALIDITY、UIDNEXT、EXISTS、RECENT、UNSEEN（按库能力）。
  - `LIST`/`LSUB`：支持参考名、通配符、SPECIAL-USE 属性、自定义文件夹与层级。
  - `STATUS`：MESSAGES、UIDNEXT、UIDVALIDITY、UNSEEN、DELETED、SIZE、DELETED-STORAGE、RECENT 按请求返回。
  - 文件夹：`CREATE`、`DELETE`、`RENAME`、`SUBSCRIBE`、`UNSUBSCRIBE`；删除非空文件夹需客户端显式处理（默认不允许删除含邮件文件夹，返回 `NO`）。
  - `APPEND`：接收完整 literal 原文保存并分配 UID，返回 `APPENDUID`；支持 flags 与 internaldate 参数。
  - `EXPUNGE`、`CLOSE`：按 `\Deleted` 语义删除并返回 EXPUNGE 响应；`CLOSE` 不返回 EXPUNGE 响应。
  - `SEARCH`：支持完整 `SearchCriteria`：ALL、序号/UID 集合、标记/关键字、日期（SINCE/BEFORE/ON、SENTSINCE/SENTBEFORE/SENTON）、头字段、SIZE（LARGER/SMALLER）、NOT/OR；TEXT/BODY 通过流式扫描生成内容匹配。
  - `FETCH`：FLAGS、INTERNALDATE、RFC822.SIZE、ENVELOPE、BODYSTRUCTURE、BODY、BODY.PEEK section、RFC822/RFC822.HEADER/RFC822.TEXT、PARTIAL、UID；正文类写出经过 `body_transfer` 限速分段。
  - `STORE`：增删替换标准标记（Seen/Answered/Flagged/Draft/Deleted）；未请求 `.SILENT` 时返回更新后的 FETCH 响应。
  - `COPY`、`MOVE`：目标文件夹不存在返回 `NO [TRYCREATE]`；成功返回 `COPYUID`（MOVE 兼容 UIDPLUS）；MOVE 对当前选中邮箱产生 EXPUNGE 通知。
  - `UID` 前缀作用于 `FETCH`/`SEARCH`/`STORE`/`COPY`/`MOVE`/`EXPUNGE`。
- `IDLE`：进入后推送新邮件 `EXISTS`/`RECENT` 与删除 `EXPUNGE` 更新，直到客户端发送 `DONE` 或连接断开；`NOOP` 在完成前附带待发送更新。
- `ID` 命令：通过本地最小补丁 fork 的 `go-imap/v2` 增加可选 `SessionID` 接口，支持读取客户端 ID 参数并返回本服务端 ID 信息。

### 4.2 EWS

- 传输：HTTP 或 HTTPS，路径可配置（默认 `/EWS/Exchange.asmx`）；同时接受 SOAP 1.1（`text/xml`）与 SOAP 1.2（`application/soap+xml`），按 `SOAPAction` 头或 SOAP body 中 action 分发；响应的 `ServerVersionInfo` 版本取自 `exchange_version` 配置（默认 `Exchange2016`）。
- 认证：
  - HTTP Basic：用户名按邮箱地址解析，密码遵循共用密码规则。
  - NTLMv2：连接级握手（Type 1 请求 -> Type 2 Challenge -> Type 3 Authenticate），密码非空时严格校验 NTLMv2 响应；密码为空时接受任意合法 NTLMv2 Authenticate 并提取用户名。握手完成后同一持久连接复用认证身份，后续请求不再重复握手；拒绝 NTLMv1。
  - Bearer：`Authorization: Bearer <token>`，使用统一令牌解析器。
  - 认证结果写入请求上下文，供后续所有操作复用。
- 支持操作：
  - 文件夹：`GetFolder`、`FindFolder`、`SyncFolderHierarchy`、`CreateFolder`、`UpdateFolder`、`DeleteFolder`。
  - 邮件：`FindItem`（限制条件：日期比较、IsRead、文件夹范围、常见字段；IndexedPageItemView 分页；SortOrder 按日期/其他常见字段；IdOnly/Default/AllProperties 常用 shape）、`GetItem`（MIME、text/html 正文、附件、InternetMessageHeaders、基本字段）、`GetAttachment`、`SyncFolderItems`（SyncState、MaxChangesReturned、Create/Update/Delete 变更）、`CreateItem`（消息/草稿）、`UpdateItem`（已读/标记/移动/删除语义）、`MoveItem`、`CopyItem`、`DeleteItem`。
  - 订阅与杂项：`Subscribe`、`Unsubscribe`、`GetEvents`（流式 HTTP 响应）、`GetPasswordExpirationDate`（返回配置的远期有效时间）。
- 流式 `GetEvents`：
  - 请求指定 SubscriptionId、连接超时分钟数；响应以 `text/xml; charset=utf-8` 保持连接，逐条写出 `NewMailEvent`，按固定间隔写心跳连接状态；到期或客户端断开时关闭并清理订阅。
  - 订阅与认证连接绑定，连接断开即清理该连接全部订阅。
- 错误规范：
  - 协议/请求级错误返回 SOAP Fault；业务级错误按 EWS 规范在 ResponseMessages 中返回逐项 `ResponseClass="Error"` + `ResponseCode` + `MessageText`（如 `ErrorItemNotFound`、`ErrorInvalidSubscription`、`ErrorInvalidSyncStateData`、`ErrorAccessDenied`、`ErrorServerBusy`）。
  - 注入的命令错误返回 `ErrorServerBusy` 形式的错误响应。

### 4.3 Graph（Microsoft Graph mail v1.0 风格）

- 传输：HTTP 或 HTTPS，基础路径可配置（默认 `/v1.0`），JSON 与 OData 约定；`Content-Type: application/json`。
- 认证：
  - `Authorization: Bearer <token>`，统一令牌解析器；缺失/无效返回 401，错误体为标准 OData 错误。
  - 令牌端点：路径匹配 `/oauth2/v2.0/token`（含可选的租户段前缀，如 `/{tenant}/oauth2/v2.0/token`），支持 `application/x-www-form-urlencoded`：
    - `grant_type=client_credentials`：校验配置的 `client_id`/`client_secret`，映射到配置的固定用户；
    - `grant_type=password`：校验 `username`/`password`（共用密码规则），映射到该用户；
    - `grant_type=refresh_token`：校验此前签发的 refresh_token，重新签发访问令牌。
    - 响应包含 `token_type: Bearer`、`expires_in`（秒）、`access_token`、`refresh_token`（password grant 签发）。令牌为不透明随机串，带 `token_ttl` 有效期；过期或未知令牌返回 401。
- 端点（均支持 `/me/...` 与 `/users/{id|userPrincipalName}/...` 前缀）：
  - 身份：`GET /me`、`GET /users/{id|upn}`。
  - 文件夹：`GET /mailFolders`、`GET /mailFolders/{id}`、`GET /mailFolders/{id}/childFolders`、`GET /mailFolders/delta`、`POST /mailFolders`、`PATCH /mailFolders/{id}`、`DELETE /mailFolders/{id}`。
  - 邮件：`GET /mailFolders/{id}/messages`、`GET /messages`、`GET /messages/{id}`、`GET /messages/{id}/$value`（原始 MIME）、`GET /messages/{id}/attachments`、`GET /messages/{id}/attachments/{aid}`、`GET /messages/{id}/attachments/{aid}/$value`、`POST /messages` 与 `POST /mailFolders/{id}/messages`（创建草稿/消息）、`PATCH /messages/{id}`（isRead 等属性）、`DELETE /messages/{id}`、`POST /messages/{id}/move`。
  - 增量：`GET /mailFolders/{id}/messages/delta`、`GET /messages/delta`，支持 `$deltatoken`/`$skiptoken`，返回 `@odata.nextLink`（未结束）与 `@odata.deltaLink`（结束）。
  - 批量：`POST /$batch`，最多 20 个子请求，保持顺序返回各项状态与响应体；超过 20 返回 400 标准错误。
- OData 查询：
  - `$filter`：支持 `receivedDateTime`/`createdDateTime`/`sentDateTime` 的 `eq/ne/gt/ge/lt/le` 与时间字面量、`isRead`/`isDraft`/`hasAttachments` 布尔比较、`subject` 的 `eq/ne/contains/startswith`、`from/emailAddress/address` 等值比较，以及 `and`/`or`/`not` 与括号；字段值按 Graph message 资源命名（camelCase）。
  - `$select`：按字段投影并始终包含 `id`。
  - `$top`：默认 10、最大 1000，非法或超过上限返回 400 或按 Graph 规则裁剪（本服务明确：超过 1000 返回 400 错误 `InvalidRequest`）。
  - `$skip`：仅非 delta 列表允许；与 `$filter`/`$orderby` 组合按 Graph 常见限制处理，非法组合返回 400。
  - `$count=true`：在响应中写 `@odata.count`。
  - `$orderby`：支持 `receivedDateTime`/`createdDateTime`/`sentDateTime` 升/降序。
  - 不支持的查询选项或字段返回 400 OData 错误。
- 资源字段：message 资源包含 Graph 真实字段：`id`、`createdDateTime`、`lastModifiedDateTime`、`receivedDateTime`、`sentDateTime`、`subject`、`bodyPreview`、`importance`、`isRead`、`isDraft`、`hasAttachments`、`sender`、`from`、`toRecipients`、`ccRecipients`、`bccRecipients`、`replyTo`、`internetMessageId`、`body`、`uniqueBody`、`internetMessageHeaders`；附件资源包含 `id`、`lastModifiedDateTime`、`contentType`、`size`、`name`、`isInline`、`contentBytes`（仅单项获取时按需返回）。folder 资源包含 Graph 真实字段（`id`、`displayName`、`parentFolderId`、`childFolderCount`、`totalItemCount`、`unreadItemCount`、`wellKnownFolderName`）。
- 错误规范：统一 `{"error":{"code":"...","message":"..."}}`；401 `InvalidAuthenticationToken`、403 `AccessDenied`、404 `ErrorItemNotFound`/`ErrorFolderNotFound`、400 `InvalidRequest`、410 `SyncStateNotFound`；注入限流返回 429 `TooManyRequests` + `Retry-After: 1`。

### 4.4 TLS

- 每个监听独立配置：
  - `mode: off`：不启用 TLS（IMAP 明文且无 STARTTLS；EWS/Graph 明文 HTTP）。
  - `mode: auto`：启动时生成自签证书（RSA 2048，SAN 覆盖 `localhost`、`127.0.0.1`、`::1` 及本机主机名），并在启动日志打印 SHA-256 指纹。
  - `mode: files`：读取 `cert_file`/`key_file`；文件缺失或无效导致启动失败（退出码 2）。
- IMAP 明文监听在 `starttls: true` 且证书可用时提供 STARTTLS；`implicit_tls_listen_addr` 非空时该端口直接 TLS 握手。EWS/Graph 在 `tls.mode != off` 时监听 HTTPS。

## 5. 配置设计

### 5.1 格式与合并规则

- 配置文件为 YAML，严格模式解析：未知字段报错；类型错误、范围错误聚合一次性报告所有问题。
- 内置默认配置与旧版默认语义一致（见 5.2 示例值）；YAML 中省略的字段继承内置默认值。
- `defaults` 可覆盖内置 Profile 默认值；`domains.<域名>.profile` 只需写要覆盖的字段，与 `defaults` 深度合并得到该域名生效 Profile。
- 域名统一小写去空白；重复域名报错。
- 校验规则：
  - 所有概率 ∈ [0,1]；所有 `min_* ≤ max_*` 且非负；`bytes_per_sec ≥ 0`；`bytes_per_sec > 0` 时要求 `chunk_min_bytes > 0` 且 `chunk_min_bytes ≤ chunk_max_bytes`；`bytes_per_sec = 0` 时允许两者为 0；权重 > 0；`min_count ≤ max_count` 且 ≥ 0。
  - 生效 Profile 的 `initial_mail.buckets` 非空；`new_mail.min_virtual_users ≥ 0`。
  - 协议监听地址非空者使用合法 `host:port`；`path`/`base_path` 以 `/` 开头；`tls.mode` 只能为 `off`/`auto`/`files`；`files` 模式证书/私钥文件必须存在且可解析。
  - `log.level`、`log.format` 为枚举值；`token_ttl > 0`；OAuth client 的 `client_id` 非空且不重复。

### 5.2 完整示例

```yaml
log:
  level: info            # debug | info | warn | error
  format: text           # text | json

admin:
  listen_addr: ""        # 空 = 关闭；建议 127.0.0.1:9090

auth:
  password: ""           # 空 = 任意密码可登录
  bearer_tokens:
    - token: "mock-token-alice"
      user: "alice@example.com"
  oauth:
    enabled: true
    clients:
      - client_id: "migration-client"
        client_secret: "secret"
        user: "alice@example.com"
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

defaults:
  pre_auth_connect:
    reject_rate: 0
    slow_greeting_min_ms: 0
    slow_greeting_max_ms: 0
  connect:
    reject_rate: 0
    slow_greeting_min_ms: 0
    slow_greeting_max_ms: 0
  network:
    reset_rate: 0
    close_rate: 0
    read_hang_min_ms: 0
    read_hang_max_ms: 0
    write_hang_min_ms: 0
    write_hang_max_ms: 0
  command:
    delay_min_ms: 0
    delay_max_ms: 0
    error_rate: 0
  body_transfer:
    bytes_per_sec: 0
    chunk_min_bytes: 1024
    chunk_max_bytes: 16384
  new_mail:
    rate: 1
    mail_size_min: 2048
    mail_size_max: 65536
    burst_probability: 0
    min_virtual_users: 100
  initial_mail:
    mail_size_min: 1024
    mail_size_max: 40960
    buckets:
      - { min_count: 3000, max_count: 20000, weight: 100 }

domains:
  "example.com":
    profile:
      network:
        reset_rate: 0.1
      command:
        error_rate: 0.05
```

### 5.3 热加载

- 后台每秒检查配置文件变更（mtime/size/content hash）。
- 读取后完整解析并校验；失败则保留旧配置，记录错误原因；成功则原子替换。
- 热加载立即生效项：认证配置、Profile（故障策略、邮件生成参数、限速等）、`mailbox.change_history`、协议 `path`/`base_path`/`exchange_version`。生效时机：新连接/新请求使用新快照；已建立连接上的后续命令/写入也读取当前快照。
- 启动期固定项：所有监听地址、TLS 配置与证书/私钥路径、管理端口地址；这些字段变化被忽略并输出告警，需重启生效。

## 6. 故障注入语义

三协议统一按 Profile 求值，错误表现按协议规范翻译。

| 配置项 | 触发时机 | 行为 |
|---|---|---|
| `pre_auth_connect.reject_rate` | TCP accept 后、任何协议字节发出前 | 立即关闭连接，不发任何字节；命中时该连接结束 |
| `pre_auth_connect.slow_greeting_min/max_ms` | 每连接首次服务器写出前 | 延迟随机毫秒数：IMAP 为问候前；EWS/Graph 为 TLS 握手首字节前（明文 HTTP 为首个响应前） |
| `connect.reject_rate` | 每连接首次认证通过后、写出认证成功对应的响应前（HTTP 即首个认证成功的请求） | 关闭连接；IMAP 先发 `* BYE` 再关闭；EWS/Graph 直接关闭连接（客户端看到连接中断/重置） |
| `connect.slow_greeting_min/max_ms` | 首个认证成功响应写出前 | 延迟随机毫秒数（每连接一次） |
| `network.reset_rate` | 每条认证后的命令/HTTP 请求开始时，以及正文每个写出分段前 | 以 `SO_LINGER=0` 发 TCP RST 并关闭连接 |
| `network.close_rate` | 同上 | 优雅关闭连接（IMAP 先发 `* BYE`）；与 reset 同时命中时 reset 优先 |
| `network.read_hang_min/max_ms` | 认证后每次连接读取前 | 延迟随机毫秒数，可被连接关闭/进程退出取消 |
| `network.write_hang_min/max_ms` | 认证后每次连接写出前 | 延迟随机毫秒数，可被连接关闭/进程退出取消 |
| `command.delay_min/max_ms` | 每条认证后 IMAP 命令 / EWS SOAP 请求 / Graph API 请求执行前 | 延迟随机毫秒数；IMAP LOGIN/AUTHENTICATE、OAuth 令牌端点、管理端点不计入 |
| `command.error_rate` | 同上 | 不执行实际命令：IMAP 回 tagged `NO [UNAVAILABLE] injected command error`；EWS 返回 `ErrorServerBusy` 错误响应；Graph 回 HTTP 429 `{"error":{"code":"TooManyRequests","message":"injected command error"}}` 并带 `Retry-After: 1` |
| `body_transfer.bytes_per_sec` | 返回邮件正文/附件的响应流 | 每个响应独立令牌桶限速（字节/秒）；0 表示不限速 |
| `body_transfer.chunk_min/max_bytes` | 限速写出时 | 每次写出随机长度分段，范围 `[min,max]`；限速为 0 时整段一次写出 |
| `new_mail.*` | 调度器 | 见 3.5 节 |
| `initial_mail.*` | 用户首次创建 | 见 3.5 节 |

补充规则：

- 每个概率/区间在每次机会独立掷骰，不设随机种子，两次运行故障位置不同；测试只能断言概率为 0 或 1 的行为。
- `body_transfer` 作用范围：
  - IMAP：`FETCH` 中 BODY/RFC822 类 section 的写出。
  - EWS：`GetItem`（含正文/附件/MIME）与 `GetAttachment` 的响应体写出。
  - Graph：`GET /messages/{id}/$value`、含正文的消息/附件响应、`attachments/{aid}/$value`。
- 延迟/挂起必须响应 context 取消，避免进程退出时泄漏 goroutine；每条连接共享 Profile 快照解析，不在热路径重复解析 YAML。
- 命令错误不改变邮箱状态；网络类故障可按协议语义中断连接。

## 7. CLI、管理端口与可观测性

### 7.1 CLI

- 子命令：
  - `mail-chaos serve [-config config.yaml]`（默认子命令，缺省配置路径 `config.yaml`）
  - `mail-chaos validate [-config config.yaml]`：离线校验，通过打印配置摘要并退出 0；失败打印全部错误路径与原因并退出 2
  - `mail-chaos profile [-config config.yaml] -user a@example.com`：输出该用户合并后的生效 Profile（YAML）
  - `mail-chaos version`：输出版本信息
- 全局选项：`-log-level`、`-log-format`（覆盖配置）。
- 退出码：0 正常；1 运行期错误；2 配置/用法错误。
- `SIGINT`/`SIGTERM` 优雅关闭：停止接收新连接，等待或取消在途请求，超时默认 5 秒（可配置 `shutdown_timeout`）。

### 7.2 可选管理端口

- `admin.listen_addr` 非空时启动只读 HTTP 服务（默认仅监听本地地址，配置为空则关闭）：
  - `GET /healthz`：200 `ok`。
  - `GET /metrics`：Prometheus 文本格式，至少包含：
    - `mailchaos_active_connections{protocol}`（gauge）
    - `mailchaos_commands_total{protocol,result}`（counter：ok/error/injected_error）
    - `mailchaos_fault_injections_total{protocol,kind}`（counter：pre_auth_reject/connect_reject/reset/close/command_error 等）
    - `mailchaos_generated_mails_total{domain}`（counter）
    - `mailchaos_users`（gauge）、`mailchaos_messages{mailbox_type}`（gauge）
  - `GET /debug/config/effective?domain=example.com`：返回该域名生效 Profile（YAML/JSON），密码与 token 不出现。
- 管理端口不参与故障注入与限速。

### 7.3 日志

- `slog` 结构化日志，级别与格式按配置。
- 启动时打印：配置文件路径、各协议监听地址、TLS 指纹、生效的默认关键配置摘要；不打印密码、令牌原文。
- 连接/请求级细节仅 debug 级别；配置重载成功/失败输出原因。

## 8. 测试策略与验收

### 8.1 单元测试

- 配置：默认值、深层合并（域覆盖 vs 继承）、未知字段/类型/范围错误聚合、非法配置退出码 2、热加载成功切换与失败保留旧配置。
- `messagegen`：同种子/大小/日期字节一致；生成总大小严格等于目标；MIME 可解析；三种变体；Envelope、BODYSTRUCTURE、section/partial 与原始报文一致；附件元数据/字节一致性。
- 存储：UID/UIDNext/UIDValidity、序号与 UID 集合、标记变更、搜索条件、移动/复制/删除/EXPUNGE、文件夹 CRUD 与跨协议映射。
- 变更日志：游标分页、窗口内增量、游标过期返回需全量/错误信号、订阅清理。
- 调度器：速率公式、边界（无用户、rate=0）、突发 2–10 封、确定时钟/RNG 下可断言。
- 认证：共用密码、静态 token、令牌签发/过期/刷新、XOAUTH2 解析、NTLMv2 校验。
- 故障策略：概率 0/1 边界、区间范围；随机分布只做范围与极端值断言，不做依赖固定序列的脆弱断言。

### 8.2 协议测试

- IMAP：
  - 用 `go-imap/v2` 客户端对进程内服务做全命令端到端测试（登录、目录、SELECT/EXAMINE、SEARCH、FETCH 各 section、STORE、COPY/MOVE、APPEND、EXPUNGE/CLOSE、UID 变体、NAMESPACE）。
  - 原始 TCP 脚本测试库客户端覆盖不到的细节：`ID`、STARTTLS、XOAUTH2、SASL-IR、literal、UIDPLUS 响应、IDLE 推送、非法命令错误。
- EWS：
  - 真实形态 SOAP 请求夹具的 golden 测试：SOAP 1.1/1.2、命名空间、ServerVersionInfo、FindItem 过滤/分页/排序、GetItem 各 shape 与 MIME/正文/附件、SyncFolderItems/Hierarchy 游标、CreateItem/UpdateItem/Move/Copy/Delete、逐项错误、GetEvents 流式与心跳、NTLM 原始握手（Type1/2/3）、Basic/Bearer。
- Graph：
  - 每个端点的 JSON/OData 契约测试：列表/详情/字段 schema、`$filter/$select/$top/$skip/$count/$orderby`、`$value`、attachments、delta 分页与 deltaLink、`$batch`（含 20 上限）、错误体与状态码、令牌端点（client_credentials/password/refresh_token/过期）。
- 跨协议一致性：
  - 同一用户经 IMAP 标记已读/移动/删除后，EWS 与 Graph 状态一致；反向同样成立。
  - 新邮件到达时 IMAP IDLE、EWS GetEvents、Graph delta 三路都能收到。
  - 同一封邮件三协议读取的原始 MIME 字节与大小一致；自定义文件夹 CRUD 三协议互见。
- 故障集成测试：真实回环 TCP 上对三协议验证 Profile 0/1 行为：拒绝、慢问候耗时下界、RST/优雅关闭、挂起可取消、命令错误形式、正文限速吞吐与分段、热加载后连接行为变化。

### 8.3 质量门禁与基准

- `go vet ./...`、`go test -race ./...` 全绿。
- 基准与内存断言：
  - 取正文/附件时内存占用随写出分段（O(chunk)）而非随消息大小线性增长；
  - 万封级存量用户创建与查询不逐封分配正文或大量对象；
  - 数百并发连接下读写正文流内存可控。

### 8.4 验收标准

1. 单二进制 + 示例配置即可同时启动 IMAP / EWS / Graph；`validate` 对非法配置输出全部错误路径并以退出码 2 结束。
2. `go list -m all` 无任何私有仓库依赖；仅使用标准库与开源库。
3. 三种协议分别完成认证、目录枚举、搜索/过滤、增量同步、正文与附件拉取、标记/移动/删除等写操作；认证与 TLS 覆盖第 4 节矩阵。
4. 第 6 节故障矩阵对三种协议均生效且错误形式符合协议规范；配置热加载、按域名覆盖、存量与新增邮件策略可通过测试实测。
5. 中等规模（约数百并发连接、数千用户、每用户万封级存量）稳定运行，正文/附件流式输出且内存可控；跨协议读取同一邮件结果一致。
