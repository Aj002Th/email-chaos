# mail-chaos 测试设计

- 日期：2026-12-22
- 适用设计：`docs/superpowers/specs/2026-12-22-email-mock-server-design.md`
- 适用范围：`docs/superpowers/plans/2026-12-22-email-mock-server.md` 的所有实现任务

## 1. 测试原则

1. **分层且独立验证**：单元测试验证内核/算法；协议契约测试验证线协议与语义；跨协议集成验证共享状态；黑盒 E2E 验证真正构建出的单二进制、监听、TLS、信号与配置热加载。E2E 不 import `internal/` 下的协议实现或服务代码，只用独立客户端走网络。
2. **不写同义反复测试**：协议测试用独立客户端（IMAP 用 `go-imap/v2/imapclient` + 原始 TCP 脚本；EWS/Graph 用手写 HTTP/SOAP/JSON 测试客户端），不复用服务端的 XML/JSON 编解码器来解析响应。golden 夹具使用真实协议形态（MS EWS 命名空间、Graph OData JSON），动态字段（时间、ID）用结构断言或固定时钟/掩码处理。
3. **可重复、无外部依赖**：不访问公网、不依赖真实邮箱账号；全部在 `127.0.0.1` 临时端口/临时目录运行；每个测试自己起停服务与清理。
4. **随机性只测 0/1 与范围**：故障概率测试只对 `0`（从不）和 `1`（总是）做确定性断言；随机分布只测范围、极端值和统计不变量，不断言固定序列。调度器/时间相关测试注入确定性 `rng` 与 fake clock，或使用轮询截止时间。
5. **避免脆弱时间断言**：E2E/并发测试用“轮询到条件成立 + 超时”代替固定 sleep；延迟下界留足余量（例如配置 60ms 断言 ≥50ms）；限速耗时用宽容下界；超时测试验证“在远小于挂起时间的期限内返回”。
6. **race 与泄漏**：所有并发路径测试跑 `-race`；长连接/订阅/IDLE/流式响应关闭后验证 goroutine 数量或连接资源回到基线，禁止后台 goroutine 泄漏。
7. **错误路径与安全边界同等覆盖**：每个端点/命令至少有一个成功、一个校验失败、一个资源不存在、一个认证失败/被拒的例子；所有注入错误检查协议规定的精确错误形式。
8. **测试数据固定可追溯**：配置构造器集中在测试辅助代码；邮件由 `messagegen.Generate(Spec{...})` 按固定 seed/size/date 生成；需要原始邮件时用 `ParseRaw` 夹具或显式 `testdata/` 文件。

## 2. 测试分层与目录

```text
go test ./...                         # 快：单元测试 + 协议契约测试 + 进程内跨协议/故障/内存测试
go test -race ./...                   # 同上，带竞态检测（Makefile 默认 test 目标）
go test -tags=e2e ./tests/e2e -v      # 黑盒 E2E：编译并启动真实 mail-chaos 进程（make test-e2e）
go test -tags=e2e -race ./tests/e2e   # 可选 E2E race（make test-e2e-race，编译 -race 二进制）
go test ./... -run '^Fuzz' -fuzztime=30s  # 或 make test-fuzz；常规 go test 仍跑 fuzz 种子语料
make test-bench                       # 基准与内存分配断言（-benchmem / 特定 memory tests）
make coverage                         # 覆盖率报告（不依赖外网）
```

目录约定：

- `internal/config`, `internal/tlsutil`, `internal/metrics`, `internal/fault`, `internal/changes`, `internal/core/messagegen`, `internal/core/mailbox`, `internal/core/identity`, `internal/core/scheduler` 及 `internal/protocol/{imap,ews,graph}` 各包内 `*_test.go` + `testdata/`（协议/夹具类包）。
- `tests/e2e/`：**独立的 `e2e` build tag 测试模块目录**，包含：
  - `harness_test.go`：编译二进制、临时配置、端口分配、子进程启动/就绪等待/日志捕获/清理。
  - `client_imap.go` / `client_ews.go` / `client_graph.go` / `client_admin.go`：只依赖标准库、`go-imap/v2/imapclient` 和测试内 XML/JSON 结构的独立客户端。
  - `smoke_test.go`, `cross_protocol_test.go`, `auth_tls_test.go`, `sync_events_test.go`, `hot_reload_test.go`, `shutdown_test.go`, `fault_matrix_test.go`, `observability_test.go`。
- 可复用测试辅助（非协议实现）放在 `internal/testutil/`（仅测试用包，不进入生产调用路径）：`WriteTempConfig`、`FreePort`/`StartTestServer`（进程内）、`WaitFor` 轮询、`RawTCPScript`、TLS 自签临时证书、`GoldenXML` 读取与比较。

## 3. 单元测试设计

### 3.1 config（`internal/config`）

表驱动 + 每个校验规则正/反例：
- 默认值完整性（每个顶层字段与 Profile 默认值逐项断言，含 `min_virtual_users=100`、`initial_mail` 默认桶、`shutdown_timeout=5s`、各协议默认监听/路径）。
- `LoadBytes`：空 YAML 得默认；完整示例可加载；`domains` 键大小写/空白规范化；深合并保留未覆盖字段；`buckets` 出现即整体替换；`ProfileFor` 未知域名返回 defaults 合并值。
- 严格校验聚合：一次输入同时含未知顶层键、未知嵌套键、概率越界、min>max、负值、非法 `tls.mode`、非法 `log.level/format`、非法 `path`/`base_path`、重复域名、重复 OAuth client_id、非法 `host:port`、`token_ttl<=0`、`change_history<1`、`bytes_per_sec>0 && chunk_min=0` 等，断言 `*ValidationError` 每条路径都出现。
- files TLS：临时生成合法 cert/key 后校验通过；不存在/不可解析/私钥不匹配报错。
- Store 热加载：`Reload` 成功切换；`Reload` 解析/校验失败返回错误且 `Current`/`ProfileFor` 保持旧值；启动期固定字段（所有监听地址/TLS 配置/证书路径/admin 地址）变化时旧值保留并记 warn；可变字段（profile、change_history、cert? 不，证书固定）更新立即反映；`Watch` 用临时文件 + 短轮询验证自动重载，`ctx` 取消后退出。
- `yaml.Marshal(Profile)` 输出键名可被 `LoadBytes` 重新读入/等价（roundtrip）。

### 3.2 tlsutil / metrics

- tlsutil：off 返回 nil；auto 生成 RSA2048 自签证书，SAN 含 `localhost/127.0.0.1/::1/host`，`Fingerprint` 为 32 组 `XX:...` 且与证书 SHA-256 一致；files 加载临时证书/缺失/错配；TLS 握手可用（`tls.Server`/`tls.Client` 回环）。
- metrics：每个指标的标签/名称/值正确；gauge 增减；counter 累加；空/并发调用安全；`WritePrometheus` 输出按标签排序且可被简单解析；nil receiver 安全（如实现支持）。

### 3.3 changes（`internal/changes`）

- 单调递增 Seq 从 1 开始；`Since` 边界（当前 seq 返回空、旧 seq 返回全部后续、窗口边界 seq 正确）；窗口裁剪与 `SetLimit` 缩小立即生效；过期游标 `ok=false`。
- 订阅者：广播；慢消费者 buffer 满时 Append 不阻塞并丢弃；cancel 后 channel 关闭且幂等；并发 Append/Subscribe/cancel 在 `-race` 下无 panic/数据竞争。
- 多用户 Journal 互不干扰。

### 3.4 messagegen（`internal/core/messagegen`）

- 确定性：同 Spec 两次生成逐字节一致；不同 MessageSeed/UserSeed/Size/Date 产生差异（可断言至少某字段/字节不同）。
- 精确大小：`Size` 覆盖 `1, 2, 50, 128, 512, 1024, 4096, 65536, 1<<20` + 多 seed；总长度严格等于 Size；极小尺寸回退仍精确。
- 三种变体：seed 扫描找到 plain / multipart/alternative / multipart/mixed；每种用 `net/mail` + `go-message` 独立解析验证 MIME 结构、边界、Content-Type、编码、`From/To/Subject/Date/Message-ID`、`Preview()`、`Envelope()`；mixed 变体附件元数据/字节长度一致。
- 随机访问：`io.ReaderAt` 契约（负 offset、越界、短读/EOF）；整封读取与随机小/大 chunk/跨段读取拼接一致；`Part` 的 header/body offset 切片等于整封对应区间；section/partial（`HeaderStart/Len`、`BodyStart/Len`）与独立解析一致。
- `ParseRaw`：对 Generate 的全部三种变体以及手工构造的异常/无头 MIME 夹具做 roundtrip；`ReadAt`/结构/附件/预览一致；空输入定义错误；无效边界不 panic。
- Fuzz 种子：`FuzzParseRaw`（任意字节不 panic、崩溃且解析失败返回 error）、`FuzzReadAt`（生成消息后随机 offset/length 不 panic、返回长度正确）。

### 3.5 mailbox（`internal/core/mailbox`）

- 用户/标准文件夹创建、邮箱规范化、标准文件夹 5 个和跨协议映射所需元数据；`GetOrCreate` 幂等。
- 初始邮件：固定 bucket min=max 与 size 范围、seed 确定性（两个相同 config 的新 store 同用户初始 UID/日期/大小/Envelope 一致）；日期在 730 天内且按 UID 单调不减；大小在配置范围；`Iterate` 按 UID 升序；初始邮件稀疏存储（`len(appended)==0`, `len(overrides)==0`，20000 封不分配逐封元数据/不触发大内存增长）；`obs` 指标增量。
- 文件夹 CRUD：创建父子、非法名（空、含 `/`、父不存在、重名）、重命名、删除空自定义、删除非空/含子文件夹拒绝、标准文件夹拒绝 rename/delete；`Folder` 的 UIDValidity/UIDNext 稳定。
- 邮件写操作：`Append` 新 UID/MessageID/Flags/Date/Version；`SetFlags` 稀疏 override（初始邮件）与追加邮件均生效，Version 递增，Journal `MailUpdated` 事件字段正确；`CopyMessage` 新 MessageID/UID、content 相同、源保留；`MoveMessage` 源删除/目标新 UID、Journal `MailMoved` 带 OldFolderID/UID；`DeleteMessage` 硬删；`Expunge` 仅删 `FlagDeleted` 且按指定 UID 集过滤、返回升序 UID、逐个 `MailRemoved`；删除后 UID 不复用（UIDNext 单调）且 `Iterate`/序号重排正确。
- 查找：`MessageByID`/`MessageByUID` 存在/不存在/跨文件夹；`Counts` 的 MESSAGES/UNSEEN/DELETED/SIZE/UIDNext/UIDValidity。
- 并发：多个 goroutine 同时 Append/SetFlags/Move/Iterate 与 Journal 读取，`-race` 下最终状态一致、无丢失更新、事件 Seq 无重复。
- Profile 热加载：修改 cfg.Store 当前配置后用户 `Profile()` 与 Journal limit 立即反映。

### 3.6 identity（`internal/core/identity`）

- 共用密码：配置空/非空、错误密码、常量时间校验（行为）；用户名规范化、空用户名拒绝。
- 静态 bearer token：有效/未知、usernameHint 匹配（大小写不敏感）与不匹配拒绝、热加载新增/删除 token。
- OAuth：`client_credentials`（正确/错误 client id/secret）、`password`（正确/错密码、发 access+refresh）、`refresh_token`（有效/未知/重复使用策略按实现）、未知 grant；`expires_in` 与 TTL 一致；fake clock 推进过期后拒绝；配置热加载 `token_ttl`/clients 生效。
- NTLMv2：测试内独立构造 Type1/Type2/Type3（MD4/HMAC-MD5）验证成功身份（`user@domain`、无 `@` 拼接、提交用户名大小写规范化）；错密码/篡改 NTProof/篡改 blob/截断消息/NTLMv1 拒绝；`auth.password=""` 时接受格式合法的任意 Type3 并提取用户名；类型错误消息拒绝；并发/重复使用状态安全。

### 3.7 scheduler（`internal/core/scheduler`）

- `EffectiveRate`：rate=0、active=0、active<min_virtual_users、active>=min_virtual_users 的公式值。
- 活跃用户：同用户多 Acquire 去重（计数/释放一次只减一次、release 幂等）、跨域名独立、取消后不产生新邮件。
- tick 行为：固定 fake clock + deterministic rand；rate/min_virtual_users 驱动到期产生一封；每封 UID 递增、Journal `MailAdded`、大小在配置范围、日期为 tick 时间；`burst_probability=1` 时数量在 2..10，`=0` 时 1 封；无活跃用户/rate<=0 不产生；`Run(ctx)` 取消后返回且无 goroutine 泄漏。

### 3.8 fault（`internal/fault`）

- `Hit(0/1)`、`RandInt` 区间边界、`Sleep` context 取消。
- 真实回环 TCP：`Listener` pre-auth reject 命中时客户端 0 字节且关闭，循环不返回被拒连接；未命中返回完好连接。
- 慢问候：`Write` 首字节前延迟下界；后续 write 不重复慢问候；拒绝连接不写任何字节。
- 挂起：read/write hang 可被 Close/ctx 立即取消（返回时间远小于配置挂起）。
- `BeforeCommand` 矩阵：reset/close 优先级（同时 1 时 reset）、命中后连接确实被 RST/关闭、command error 不关闭连接、`delay` 延迟下界、metrics 计数。
- `BodyWriter`：`bytes_per_sec=0` 单次写出；>0 按 `chunk_min/max` 分段且总字数一致、耗时下界、chunk 范围断言；每个 chunk 前 reset/close 故障命中时返回 error 并关闭连接；`OnClose` 回调一次；`Close` 幂等。
- `ResetConn` 处理被 `tls.Conn`/包装的 TCP 连接。

## 4. 协议契约测试（进程内真实监听）

### 4.1 IMAP

**正常路径（go-imap/v2/imapclient 端到端，真实 loopback listener）**
- 认证：LOGIN、AUTHENTICATE PLAIN、XOAUTH2（header token + SASL-IR）、失败凭据/未知用户、AUTH 状态错误。
- 能力广告：CAPABILITY/CAPABILITY after auth；断言广告集合只包含真正实现项（含 ID/NAMESPACE/MOVE/UIDPLUS/SPECIAL-USE/IDLE/UNSELECT/STARTTLS 条件项；不广告 IMAP4rev2）。
- 邮箱：LIST/LSUB（参考名、`*`/`%`、SPECIAL-USE 属性、父子层级、自定义文件夹）、SELECT/EXAMINE、STATUS 各项、CREATE/DELETE/RENAME/SUBSCRIBE/UNSUBSCRIBE、NAMESPACE、ID。
- 邮件读取：APPEND（flags/date、literal、APPENDUID、超限拒绝）、FETCH 请求项矩阵（FLAGS/INTERNALDATE/RFC822.SIZE/ENVELOPE/BODYSTRUCTURE/BODY/BODY.PEEK 各 section/PARTIAL/RFC822/RFC822.HEADER/RFC822.TEXT/UID）、UID FETCH；正文/附件字节与 messagegen 一致。
- 搜索：ALL、序号集、UID 集、SEEN/UNSEEN/ANSWERED/FLAGGED/DRAFT/DELETED/NotFlag、LARGER/SMALLER、SINCE/BEFORE/ON/SENTSINCE/SENTBEFORE/SENTON、HEADER（From/To/Subject/Date/Message-ID，大小写不敏感字段名）、TEXT/BODY、OR/NOT 组合；结果序号/UID 集合断言。
- 写操作：STORE add/remove/replace（含 .SILENT）、COPY/MOVE（目标不存在 `NO [TRYCREATE]`、COPYUID/UIDPLUS、移动后源/目标状态）、EXPUNGE/UID EXPUNGE/CLOSE/UNSELECT、STORE \Deleted 后 EXPUNGE 序号重排。
- IDLE/NOOP：新邮件触发 `* EXISTS`、删除触发 `* EXPUNGE`、DONE 结束、NOOP 带出更新；并发连接互不干扰。
- 原始 TCP wire 测试：问候/ID NIL 与列表/SASL-IR/非法命令 BAD/认证前状态限制/多 literal/`UID` 响应格式/STARTTLS 握手（`tls.Client`）与隐式 TLS（`tls.NewListener`）/`* BYE`/断连清理。
- 故障：profile 0/1 验证 command error 精确文本与 code、connect reject `* BYE`、reset 中断、body writer 限速与复位（与 Task 9/17 协作）。

### 4.2 EWS

夹具放在 `internal/protocol/ews/testdata/*.xml`：真实形态 SOAP 1.1/1.2 请求（含微软命名空间、`SOAPAction` 或 body action、`RequestServerVersion`）。

- 传输/版本：SOAP 1.1 与 1.2 响应 Content-Type 与 namespace 正确；`ServerVersionInfo` 随配置 `Exchange2010/2013/2016/2019`（含热加载）变化；路径不匹配 404；请求大小上限 413；未知 action/SOAP 格式错误返回 SOAP Fault。
- 认证矩阵：Basic 正确/错误/缺失；Bearer 静态与 OAuth；NTLMv2 原始握手（Type1→Type2 401→Type3 200，持久连接复用身份，错误签名拒绝，NTLMv1 拒绝）；无认证 401 带 `WWW-Authenticate`。
- 文件夹：GetFolder 各 shape、DistinguishedFolderId（inbox/sentitems/drafts/junkemail/deleteditems/msgfolderroot）与 FolderId、不存在返回 `ErrorFolderNotFound`；FindFolder shallow/deep 可见默认+自定义/层级；CreateFolder/UpdateFolder/DeleteFolder 与 IMAP/Graph 同步。
- 查找/读取：FindItem 的 Restriction（日期比较各操作符、IsRead、HasAttachments、父文件夹范围）、SortOrder（DateTimeReceived/DateTimeCreated/Subject asc/desc）、IndexedPageItemView 分页/IncludesLastItemInRange/TotalItemsInView、shape（IdOnly/Default/AllProperties）；GetItem 各 shape + IncludeMimeContent（MIME 与 IMAP/Graph 一致）+ BodyType Text/HTML + 附件元数据 + 不存在 `ErrorItemNotFound`；GetAttachment 内容字节与生成器附件一致/错误 AttachmentId；GetPasswordExpirationDate。
- 同步：SyncFolderHierarchy 首次全量、增量 create/update/delete、无变化空响应、过期/非法 SyncState `ErrorInvalidSyncStateData`；SyncFolderItems 首次全量、增量 add/update/move/delete、`MaxChangesReturned` 分页无遗漏、过期/非法状态错误、删除项只给 tombstone。
- 写：CreateItem（草稿/消息、文件夹归属）、UpdateItem（IsRead/Subject 等，ChangeKey 变化）、MoveItem、CopyItem（新 ItemId）、DeleteItem（HardDelete vs MoveToDeletedItems 行为）、DeleteFolder 非空/标准拒绝、非法 ItemId 错误。
- 流式订阅：Subscribe/Unsubscribe；GetEvents 长连接流式返回 `NewMailEvent`（新邮件 ItemId/ParentFolderId）、按配置心跳间隔（测试缩短 interval）写出、超时/客户端断开/连接关闭后清理订阅并结束 goroutine；未知 SubscriptionId 返回 `ErrorInvalidSubscription`；事件不丢可经 SyncFolderItems 补全（慢消费者场景）。
- 错误规范：逐项 `ResponseClass="Error"` + `ResponseCode`/`MessageText` 与 SOAP Fault 的区分；注入 command error 精确返回 `ErrorServerBusy`；认证 401。

### 4.3 Graph

测试客户端用标准库 `net/http` + 独立 JSON map/结构断言，不引用服务端 DTO 编解码。

- 路径/认证：base_path 定制与热加载；`/me` 与 `/users/{id|upn}`；无/无效/过期 token 401 `InvalidAuthenticationToken`；用户不匹配 403 `AccessDenied`；token 端点（client_credentials/password/refresh_token/未知 grant/错 secret/错 Content-Type/过期/未知 refresh）状态码与 OAuth 错误体。
- 文件夹：GET `/mailFolders`（标准 5 个 + wellKnownFolderName/displayName/parentFolderId/childFolderCount/totalItemCount/unreadItemCount）、`/mailFolders/{id}`、`/childFolders`、`$select`/`$top`/`$skip`/`$count`/`$orderby`、POST/PATCH/DELETE 及错误（标准/非空删除、不存在 404 `ErrorFolderNotFound`）。
- 邮件列表/详情：`/mailFolders/{id}/messages` 与 `/messages`；`$filter` 全操作符表（receivedDateTime/createdDateTime/sentDateTime 比较、isRead/isDraft/hasAttachments、subject eq/ne/contains/startswith、from/emailAddress/address eq、and/or/not/括号）、非法字段/操作符/语法 400 `InvalidRequest`；`$select` 投影且总含 id、非法字段 400；`$top` 默认 10/最大 1000/`1001` 400/非数字 400；`$skip` 分页、`$count=true` 的 `@odata.count`；`$orderby` 升/降；`@odata.nextLink` 跟随翻页；详情字段 schema 完整（id、createdDateTime、lastModifiedDateTime、receivedDateTime、sentDateTime、subject、bodyPreview、importance、isRead、isDraft、hasAttachments、sender、from、toRecipients、ccRecipients、bccRecipients、replyTo、internetMessageId、internetMessageHeaders、body、uniqueBody 等）；不存在 404 `ErrorItemNotFound`。
- 原始 MIME/附件：`GET /messages/{id}/$value` 字节与 IMAP/EWS 一致且长度等于 Size；`/attachments` 列表无 contentBytes；单项附件 contentBytes base64 解码与 `/attachments/{aid}/$value` 一致；不存在附件/消息错误。
- Batch：`POST /$batch`（及 `/<base>/$batch`、用户前缀）1 个、混合成功/失败、20 个成功、21 个 400 `InvalidRequest`、保持 id 顺序与各项 status/headers/body、相对 URL 解析、非法 JSON 400。
- Delta：首次初始分页 + nextLink + deltaLink；增量 update/create/move/delete（`@removed`）；全用户与文件夹范围；$top 分页游标拼接无重复/漏项；过期 delta 410 `SyncStateNotFound`；非法 token 400；delta+skip 400；`$select`/`$filter` 与 delta 组合按约定。
- 写：POST `/messages` 与 `/mailFolders/{id}/messages`（草稿/isDraft/文件夹归属）、PATCH isRead/Subject（不支持字段/非法值 400）、POST move（目标 well-known/ID，错误目标 404）、DELETE（移入 deleted items 语义）；与 IMAP/EWS 共享状态验证。
- 错误体统一性：全部错误响应为 `{"error":{"code","message"}}` 且 Content-Type application/json；429 注入含 `Retry-After: 1`、code `TooManyRequests`。

## 5. 跨协议集成测试（进程内，真实 TCP/HTTP）

- 使用 `server.Server.Start` 启动完整协议栈（IMAP/EWS/Graph/admin，临时端口），或协议包各自启动；固定配置 `initial_mail` 小数量、`new_mail.rate=0` 便于确定性，另测 scheduler。
- 内容一致性：对同一封生成邮件（纯文本/alternative/mixed 变体）分别用 IMAP `BODY.PEEK[]`、EWS `GetItem IncludeMimeContent`、Graph `$value` 读取，断言字节完全相同、大小等于 `MessageMeta.Size`；对 APPEND/Graph 创建/EWS CreateItem 的客户端原始邮件同样断言。
- 状态一致性：三协议任一方标记已读/Flag/移动/复制/删除/创建文件夹/重命名/删除文件夹后，另外两方立即可见且值一致；标准文件夹映射（IMAP INBOX/Sent/Drafts/Junk/Trash，EWS Inbox/Sent Items/...，Graph wellKnownFolderName）一致。
- 同步事件：三协议同时订阅/IDLE/流式/delta；通过 IMAP APPEND 或 EWS CreateItem 或 Graph POST 创建新邮件，三路都能收到通知并可读取到同一邮件；通过 scheduler 生成的 new_mail 也可在三路观察到（轮询截止）。
- 并发：IMAP+EWS+Graph 并发读/写同一用户，`-race` 下无竞态；最终 mailbox 状态与 Journal 单调一致。
- 故障矩阵（覆盖三协议 × 各故障维度，0/1 profile）：pre-auth reject（0 字节）、connect reject、slow greeting（耗时下界）、read/write hang 可取消、command delay（耗时下界）、command error（IMAP NO [UNAVAILABLE] / EWS ErrorServerBusy / Graph 429+Retry-After）、network reset/close 优先级与连接状态、body_transfer 限速/分段（大正文/附件耗时与字节完整）、按域名覆盖（同实例两个域名用户行为不同）、热加载切换故障、startup-fixed 变更忽略。
- 内存/性能门禁：`messagegen` 16MB 消息顺序读 32KB chunk 的分配量 O(chunk)（测试内通过 `testing.Benchmark`/`runtime.MemStats` 断言分配上限与基准记录）；mailbox 20000 封初始用户稀疏内存断言；并发连接下内存不随单封正文线性增长；关键路径基准 `BenchmarkMessageStream`、`BenchmarkMailboxIterate`、`BenchmarkFetchBody`、`BenchmarkGraphList`。

## 6. 黑盒 E2E（`tests/e2e`，真实二进制）

### 6.1 进程与配置夹具

- 每个测试先 `go build -race?`（可缓存构建产物，一次构建共享）到临时目录；用临时 YAML 配置（`listen_addr: 127.0.0.1:0` 或预分配空闲端口、临时 TLS 文件路径、临时日志目录）启动 `mail-chaos serve -config <path>`。
- 就绪检测：等待 admin `/healthz`（若 admin 关闭则轮询对应协议 TCP 可连接/IMAP 问候）并带超时；测试失败/结束时 `t.Cleanup` 发送 SIGTERM→SIGKILL 并等待回收；捕获 stdout/stderr 供断言退出码、日志字段和脱敏检查。
- 独立客户端只通过 TCP/HTTP 访问：IMAP `go-imap/v2/imapclient`，EWS 最小 SOAP HTTP 客户端，Graph net/http JSON 客户端，NTLM 客户端 helper。

### 6.2 E2E 场景

| 测试 | 覆盖内容 |
|---|---|
| `TestE2ESmokeAllProtocols` | 真实二进制 + 示例风格配置一次启动 IMAP/EWS/Graph/admin；`/healthz`；三协议认证、列文件夹、拉取同一封邮件；字节/大小一致；无 stderr panic |
| `TestE2ECLIAgreement` | `version`；合法/非法配置 `validate` 退出码 0/2 与输出；`profile -user` 输出合并 Profile；坏 flag/未知子命令退出码 2；`serve` 坏配置退出 2 且不监听 |
| `TestE2EAuthTLSMatrix` | 明文/STARTTLS/隐式 TLS/HTTPS 自签（TLS auto 打印指纹）；IMAP LOGIN/PLAIN/XOAUTH2；EWS Basic/NTLMv2/Bearer；Graph OAuth token 流程与静态 Bearer；错误凭据；TLS `files` 配置 |
| `TestE2ECrossProtocolLifecycle` | 三协议客户端完整生命周期：初始邮件读取、标记已读、STORE/Update/PATCH 互通、移动/复制/删除、文件夹 CRUD、附件/正文 MIME 字节一致、搜索/过滤分页 |
| `TestE2ESyncAndEvents` | IMAP IDLE、EWS Subscribe/GetEvents、Graph delta 同时监听；经另一协议创建/移动/删除邮件触发三类通知；scheduler 高速率（大 rate/min_virtual_users=1）轮询等待新邮件三路可见；超时/断连清理 |
| `TestE2EHotReload` | 运行中改配置 `network.reset_rate`/command.error_rate 立即影响已有连接下一条命令；改 auth  password/追加 token 立即生效；坏配置回滚保持旧行为；改监听地址/TLS 被忽略并 stderr 有 warn；配置摘要日志脱敏 |
| `TestE2EGracefulShutdown` | 活跃 IMAP IDLE/大 FETCH(限速中)、EWS GetEvents 流、Graph 慢响应、hang 连接；发 SIGINT/SIGTERM，在 `shutdown_timeout` 附近退出码 0，客户端观察到关闭，子进程无残留；`/healthz` 断开 |
| `TestE2EFaultMatrix` | 表驱动真实二进制 profile 0/1：pre_auth reject（0 字节）、connect reject、slow greeting timing、read/write hang（含 shutdown 取消）、command delay、command error 精确线格式（IMAP/EWS/Graph）、reset/close 优先级与客户端错误、body_transfer 限速/分段/字节完整、per-domain 覆盖（两域名不同行为）、initial/new mail size/count |
| `TestE2EAdminAndObservability` | `/metrics` 覆盖协议与故障计数随操作增长、`/debug/config/effective?domain=` 返回 Profile 且不含 password/token、结构化 text/json 日志级别/字段、启动日志含监听地址与 TLS 指纹、不泄露凭据 |
| `TestE2EConcurrentClients` | 多连接并发 IMAP/EWS/Graph 读写/搜索/delta，无 panic/错误、最终状态一致；`make test-e2e-race` 时使用 `-race` 构建二进制再跑核心场景 |

## 7. 模糊与负面测试

- Fuzz 目标（均带种子语料，常规 `go test` 跑种子，`make test-fuzz` 长跑）：
  - `FuzzMessagegenParseRaw`：任意字节可解析或返回 error，不 panic。
  - `FuzzGraphFilter`：任意 `$filter` 字符串解析为表达式或 400，不 panic/不无限循环。
  - `FuzzEWSSOAPAction`：任意 SOAP body/action 返回 SOAP Fault 或错误，不 panic。
  - `FuzzIMAPCommand`：对原始 TCP 发送任意命令（限制长度）服务器不崩溃、回 BAD/NO 或关闭连接。
- 资源边界：IMAP APPEND 超上限返回 `NO [TOOBIG]`；HTTP body 超 8MB 返回 413；$top >1000 / batch >20 / 超长 header/query 返回 4xx；恶意 attachments/filename 不导致路径或 header 注入；nil/空/关闭连接取消无泄漏。

## 8. 覆盖与质量门禁（Makefile）

- `make test`：`go test ./... -race`（单元 + 协议 + 进程内跨协议/故障/内存；不跑 E2E）。
- `make test-e2e`：`go test -tags=e2e ./tests/e2e -v`（先构建二进制）。
- `make test-e2e-race`：`go build -race -o tmp/mail-chaos-race ./cmd/mail-chaos` 后以环境变量指向该二进制跑 E2E 核心用例。
- `make test-fuzz`：对 4 个 fuzz target 各跑短时间（例如 15s）后退出非零失败。
- `make test-bench`：`go test ./internal/core/messagegen ./internal/core/mailbox ./internal/protocol/... -bench . -benchmem -run '^$'` + 内存断言测试。
- `make coverage`：`go test ./... -coverprofile=coverage.out` 并打印每包覆盖率；目标参考：config/tlsutil/metrics/fault/changes/messagegen/mailbox/identity/scheduler ≥85% 语句，协议包 ≥80%，E2E 覆盖跨进程路径；不把覆盖率数字作为唯一门禁，缺口由 review 检查。
- `make check`：`go test ./... -race && go vet ./... && make test-e2e && go list -m all` 并检查输出不含 `ksogit`/私有模块。
- 不稳定处理：若测试失败，按 systematic-debugging 找根因并修正实现/夹具，不放宽容忍随机序列或依赖固定 sleep；确定性测试不可通过重试掩盖。
- 人工兼容性 smoke（不进自动门禁，写入 README）：可选地用 Thunderbird/Outlook /curl 连接示例配置验证真实客户端握手与基本拉取，记录结果。
