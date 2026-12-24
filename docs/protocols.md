# 协议支持与客户端接入

`mail-chaos` 是内存态邮件协议模拟器，不是完整的 Exchange/Microsoft Graph 服务器实现。本文档列出各协议**实际支持的命令/接口、认证方式、响应格式和已知边界**，便于判断某个客户端或测试脚本能否直接接入。配置字段见 [`configuration.md`](configuration.md)。

三种协议共享同一份内存邮箱状态：

- 用户由邮箱地址唯一标识，统一转为小写。
- 默认标准文件夹：`INBOX` / `Sent` / `Drafts` / `Junk` / `Trash`（内部 ID 分别为 `inbox` / `sent` / `drafts` / `junk` / `trash`）。
- 同一封邮件的标记、移动、删除、新邮件事件在三协议间保持一致；邮件内容由确定性消息生成器按需生成。
- 协议间标记映射：IMAP `\Seen` ↔ EWS `IsRead` ↔ Graph `isRead`；IMAP `\Draft` ↔ EWS `IsDraft` ↔ Graph `isDraft`；`\Flagged` ↔ `IsFlagged`；`\Answered`、`\Deleted` 按 IMAP/EWS 语义保存。
- 移动/复制到另一文件夹会为目标邮件分配新 UID/新消息 ID，源邮件移动后从源文件夹移除；EWS/Graph 的外部 ID 内含文件夹信息，跨文件夹或移动后的旧 ID 不再解析到目标邮件（避免误定位）。

## 1. 认证方式总览

| 协议 | 方式 | 说明 |
|---|---|---|
| IMAP | `LOGIN user pass` | 用户名邮箱 + 共享密码 `auth.password`（空密码配置时任意密码通过）。 |
| IMAP | `AUTHENTICATE PLAIN` | SASL PLAIN；identity 与 username 不一致时拒绝。 |
| IMAP | `AUTHENTICATE XOAUTH2` | token 可为静态 `bearer_tokens` 或 OAuth access token；支持 SASL-IR。 |
| EWS | `Authorization: Basic base64(email:password)` | 共享密码登录。 |
| EWS | `Authorization: Bearer <token>` | 静态 token 或 OAuth access token。 |
| EWS | `Authorization: NTLM <base64>` | NTLMv2 Type1/Type2/Type3 握手；用户名+域名形式化为邮箱，密码校验使用共享密码。每次请求需携带授权头（当前不保留连接级无头认证缓存）。 |
| Graph | `Authorization: Bearer <token>` | 静态 token 或 OAuth access token；除 OAuth token 端点外所有 API 均需此头。 |
| Graph | OAuth token 端点 | `client_credentials`、`password`、`refresh_token` 三种 grant，见下文。 |

用户名统一小写化；密码为空配置时 `CheckPassword` 对任意密码返回 true（测试环境方便，但不适合暴露到不可信网络）。

---

## 2. IMAP

实现依赖上游 `github.com/emersion/go-imap/v2 v2.0.0-beta.10` 的 `imapserver`，会话逻辑在 `internal/imap`。

### 2.1 能力与命令

配置后实际广告的能力集合由 `imapserver` 依据实现自动组合，主要包括：

- `IMAP4rev1`
- `AUTH=PLAIN`、`AUTH=XOAUTH2`、`SASL-IR`、`LITERAL-`（库提供）
- 普通监听在 `starttls: true` 且 TLS 可用时广告 `STARTTLS`
- 认证后：`NAMESPACE`、`UIDPLUS`、`MOVE`、`SPECIAL-USE`、`IDLE`、`UNSELECT`、`ENABLE`、`UTF8=ACCEPT`（库提供）

**不广告也不支持 `ID`（RFC 2971）**；客户端发送 `ID` 会得到 `BAD`。

支持的命令/流程：

| 类别 | 能力 |
|---|---|
| 认证/连接 | `CAPABILITY`、`LOGIN`、`AUTHENTICATE`（`PLAIN`、`XOAUTH2`）、`STARTTLS`（仅普通监听且开启时）、`NOOP`、`LOGOUT`、`ENABLE`（库支持） |
| 文件夹 | `LIST`/`LSUB`（引用名、通配符、SUBSCRIBED 过滤、SPECIAL-USE 属性）、`NAMESPACE`、`CREATE`（可建嵌套 `A/B`）、`DELETE`（仅空自定义文件夹）、`RENAME`（仅自定义文件夹）、`SUBSCRIBE`/`UNSUBSCRIBE` |
| 选择/状态 | `SELECT`、`EXAMINE`（只读，禁止 STORE/EXPUNGE/MOVE）、`UNSELECT`、`STATUS`（`MESSAGES`、`UIDNEXT`、`UIDVALIDITY`、`UNSEEN`、`DELETED`、`RECENT`、`SIZE`；不支持 `HIGHESTMODSEQ`/`APPENDLIMIT`/`DELETED-STORAGE`） |
| 追加/读取 | `APPEND`（flags、内部日期、literal，返回 `APPENDUID`，单封上限 64 MiB，超限 `NO [TOOBIG]`）、`FETCH`/`UID FETCH`（FLAGS、INTERNALDATE、RFC822.SIZE、ENVELOPE、BODYSTRUCTURE、BODY/BODY.PEEK section、RFC822 系列、PARTIAL、PART）；`BODY[HEADER.FIELDS ...]` / `HEADER.FIELDS.NOT` 支持根消息和 MIME 子部分过滤 |
| 搜索 | `SEARCH`/`UID SEARCH`：序号/UID 集合、`SEEN`/`UNSEEN`/`ANSWERED`/`FLAGGED`/`DELETED`/`DRAFT` 及 `NOT`、`LARGER`/`SMALLER`、`SINCE`/`BEFORE`/`SENTSINCE`/`SENTBEFORE`、`HEADER`（识别 Subject/From/To/Message-ID/Date）、`TEXT`/`BODY`、`NOT`、`OR` |
| 修改 | `STORE`/`UID STORE`（set/add/remove、`.SILENT`）、`COPY`/`UID COPY`、`MOVE`/`UID MOVE`（支持 UIDPLUS `COPYUID`，使用目标文件夹 UIDVALIDITY；同邮箱 MOVE 返回 NO）、`EXPUNGE`/`UID EXPUNGE` |
| 推送 | `IDLE`：新邮件推 `EXISTS`/`RECENT`，删除推 `EXPUNGE`，直到 `DONE` 或断开；`NOOP` 在完成前附带待发送更新 |

### 2.2 边界与注意事项

- 搜索 `TEXT`/`BODY` 当前都流式扫描整封原始消息（包含头部），没有严格区分仅正文；`HEADER` 只识别上面列出的常用字段，不解析任意自定义头。
- `BODYSTRUCTURE` 的文本 `NumLines` 按实际正文换行计数；扩展字段为基础实现。
- `EXAMINE` 只读状态在 `STORE`/`EXPUNGE`/`MOVE` 上强制返回 `NO`；`COPY` 不改当前邮箱，允许。
- 文件夹名分隔符固定为 `/`；标准文件夹不可重命名/删除；非空文件夹不可删除；重命名只取最后路径段。
- 不支持 IMAP4rev2、CONDSTORE/QRESYNC、BINARY、SEARCHRES、LIST-EXTENDED/STATUS、ACL、SORT 等未列出扩展。
- 邮件正文/附件响应经过 `body_transfer` 限速与分段；`FETCH` 非 PEEK 标记 `\Seen`，`EXAMINE` 下不标记。
- 失败命令返回标准 tagged `NO`/`BAD`；注入命令错误返回 `NO [UNAVAILABLE] injected command error`。

### 2.3 接入示例

```sh
# 明文或 STARTTLS 端口（按配置）
openssl s_client -connect 127.0.0.1:1143 -starttls imap
# 隐式 TLS 端口（tls.mode auto/files 时）
openssl s_client -connect 127.0.0.1:1993
```

使用 `go-imap/v2` 客户端时：

```go
c, _ := imapclient.DialInsecure("127.0.0.1:1143", nil)
defer c.Close()
_ = c.Login("alice@example.com", "secret").Wait()
_, _ = c.Select("INBOX", nil).Wait()
msgs, _ := c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{
    UID: true, Envelope: true, BodySection: []*imap.FetchItemBodySection{{Peek: true}},
}).Collect()
```

`XOAUTH2` SASL 字符串格式：`user=alice@example.com\x01auth=Bearer <token>\x01\x01`。

---

## 3. EWS

EWS 是基于 SOAP 的 Exchange Web Services 子集，使用 Go 标准库 `net/http` + `encoding/xml` 手写实现（不使用任何 EWS SDK）。入口路径由 `protocols.ews.path` 决定，默认 `/EWS/Exchange.asmx`。

### 3.1 请求/响应约定

- 仅 `POST`；`Content-Type` 为 `text/xml` 或 `application/soap+xml`（包含 `soap+xml` 时返回 SOAP 1.2 命名空间/响应，否则 SOAP 1.1）。
- SOAP Body 第一个子元素名即 Action；支持 `<m:Action>` 这类元素名形式，也兼容 `SOAPAction` 头仅作为回退。
- 请求体上限 8 MiB；超限返回 HTTP 413。
- 响应头：SOAP 1.1 `text/xml; charset=utf-8`，SOAP 1.2 `application/soap+xml; charset=utf-8`；成功时 HTTP 200。
- `ServerVersionInfo Version` 取配置 `protocols.ews.exchange_version`。
- 认证失败：HTTP 401，`WWW-Authenticate: Basic realm="EWS", NTLM`。

错误模型：

- 协议/请求级错误（非法 XML、缺 SOAP Body、未知 Action）：HTTP 400 SOAP Fault。
- 业务级错误：HTTP 200 + `ResponseMessages` 中 `ResponseClass="Error"`、`ResponseCode`/`MessageText`（支持逐项错误，例如 `ErrorItemNotFound`、`ErrorFolderNotFound`、`ErrorInvalidRequest`、`ErrorInvalidOperation`、`ErrorInvalidSyncStateData`、`ErrorInvalidSubscription`、`ErrorServerBusy`）。
- 注入 `command.error_rate` 返回 HTTP 200 的 `ErrorServerBusy` 响应。

### 3.2 支持的 SOAP Action

| 类别 | Action | 说明 |
|---|---|---|
| 文件夹读取 | `GetFolder` | 支持 `FolderId`/`DistinguishedFolderId`（`inbox`、`sentitems`、`drafts`、`junkemail`、`deleteditems`），可批量，返回文件夹 DTO（Id、ParentFolderId、DisplayName、TotalCount、UnreadCount、ChildFolderCount）。 |
| | `FindFolder` | 可选 `ParentFolderIds`、`Traversal`（`Deep` 递归后代/`Shallow` 直接子文件夹）、`IndexedPageFolderView`（Offset/MaxEntriesReturned）；非法父文件夹返回 `ErrorFolderNotFound`。不传 ParentFolderIds 时返回全部文件夹。 |
| 邮件读取 | `FindItem` | `ParentFolderIds`（缺省为 Inbox；非法父文件夹返回错误）、`Restriction`（`And`/`Or`/`Not`、`IsEqualTo`/`IsNotEqualTo`/`IsGreaterThan`/`IsGreaterThanOrEqualTo`/`IsLessThan`/`IsLessThanOrEqualTo`/`Contains`；字段支持 IsRead、HasAttachments、DateTimeReceived、Subject、From）、`SortOrder`（按日期/Subject/From/Size，`Order="Ascending|Descending"`）、`IndexedPageItemView`（Offset/MaxEntriesReturned）。返回完整 Item XML 超集。 |
| | `GetItem` | 支持多个 `ItemId`、`IncludeMimeContent`（`t:MimeContent` base64）、`BodyType`（`Text`/`HTML`）。响应流式输出 XML/正文转义/MIME base64。 |
| | `GetAttachment` | 支持多个 `AttachmentId`，返回附件元数据与 base64 `<t:Content>`；响应流式输出。 |
| | `GetPasswordExpirationDate` | 返回当前 UTC 时间 + 1 年的 `PasswordExpirationDate`（兼容探测请求）。 |
| 同步 | `SyncFolderHierarchy` | 初始返回全部文件夹 `Create` 和 `SyncState`（`h:<seq>`）；带状态返回增量文件夹 created/renamed/deleted；过期/非法状态 `ErrorInvalidSyncStateData`。 |
| | `SyncFolderItems` | 支持 `MaxChangesReturned` 分页、初始完整同步、增量 Create/Update/Delete；移动产生旧位置 tombstone（使用移动前旧 ItemId）+ 目标 Create；`IncludesLastItemInRange`、`SyncState`（增量 `i:<seq>`，初始分页内部游标 `p:<baseSeq>:<offset>`）；过期/非法状态报错。 |
| 订阅/事件 | `Subscribe` | 分配 `SubscriptionId`，绑定当前认证邮箱，默认 5 分钟有效；需要 `GetEvents` 消费并保持流。 |
| | `Unsubscribe` | 只能取消自己邮箱的订阅；未知/过期/他人订阅返回 `ErrorInvalidSubscription`。 |
| | `GetEvents` | 长连接流式返回 `GetEventsResponse`/`ResponseMessages`/`GetEventsResponseMessage` 包裹的 `Notification`/`NewMailEvent`；按 `Timeout`（分钟，默认 1）或客户端断开结束并清理订阅；周期心跳当前写 XML 注释 `<!-- heartbeat -->`（固定 15 秒）。仅推送 `MailAdded` 类型事件。 |
| 文件夹写 | `CreateFolder` | 创建自定义文件夹（`DisplayName` + 可选 `ParentFolderId`）；返回 `<t:Folder>`。 |
| | `UpdateFolder` | 通过 `FolderId` 更新 `DisplayName`（仅自定义文件夹）；标准文件夹返回 `ErrorInvalidOperation`。 |
| | `DeleteFolder` | 仅删除空自定义文件夹；非空/标准文件夹报错。 |
| 邮件写 | `CreateItem` | 创建邮件/草稿（`Subject`、`Body`、`ToRecipients`、`From`、`IsDraft` 默认 true；`SavedItemFolderId` 缺省为 Drafts）；拒绝 Subject/From/To 中 CR/LF/NUL/控制字符（`ErrorInvalidRequest`）。 |
| | `UpdateItem` | 当前支持 `IsRead` 布尔更新；非法/缺失 ItemId 返回逐项错误。其他字段更新不在支持范围。 |
| | `MoveItem` / `CopyItem` | 支持多个 `ItemId` 和 `ToFolderId`；目标不存在 `ErrorFolderNotFound`；逐项返回 Success/Error（坏 ID `ErrorInvalidRequest`，找不到 `ErrorItemNotFound`，移动失败 `ErrorInvalidOperation`）。 |
| | `DeleteItem` | `DeleteType` 支持 `MoveToDeletedItems`（默认）和 `HardDelete`；逐项返回 Success/Error。 |

### 3.3 EWS 边界与已知限制

- XML 解析是简化的通用树解析器，不校验完整 SOAP/WSDL schema；不实现 WS-Security、SAML、Exchange 管理命令、日历/联系人/任务。
- **`ItemShape` / `FolderShape` 未按请求裁剪**：当前返回完整字段超集（IdOnly、Default、AllProperties 等不会减少返回字段）；优点通常兼容，缺点是大请求流量与严格 golden 测试不一致。
- 真实 EWS 客户端可能依赖更多 Action、精确 Restriction/Sort 字段和 shape 行为；本项目定位为可控测试/mock 子集。
- `GetEvents` 使用简化事件流与注释心跳；`Subscribe` 订阅绑定邮箱并有超时清理，但不支持完整 EWS 事件类型矩阵。
- NTLMv2 只实现 Type1/Type3 验证，不持久化连接级认证状态；每个请求需带授权头。
- 文件夹/邮件的内部 ID 是稳定编码值（如 base64url），不要跨用户复用；ItemId 内含文件夹与消息标识。

### 3.4 SOAP 示例

```bash
curl -sS -u alice@example.com:secret \
  -H 'Content-Type: text/xml; charset=utf-8' \
  -d '<?xml version="1.0"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"
            xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages"
            xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types">
  <s:Body>
    <m:GetFolder>
      <m:FolderIds><t:DistinguishedFolderId Id="inbox"/></m:FolderIds>
    </m:GetFolder>
  </s:Body>
</s:Envelope>' \
  http://127.0.0.1:8443/EWS/Exchange.asmx
```

Bearer 方式把 `-u` 换成 `-H 'Authorization: Bearer <token>'`。SOAP 1.2 客户端用 `Content-Type: application/soap+xml` 和 `http://www.w3.org/2003/05/soap-envelope`。

---

## 4. Graph

Graph 是 Microsoft Graph mail v1.0 风格 REST/OData 子集，基于 Go 标准库手写实现（不使用微软官方 SDK）。基础路径 `protocols.graph.base_path`，默认 `/v1.0`。

### 4.1 鉴权和 OAuth token 端点

API 除 token 端点外都要求：

```http
Authorization: Bearer <static-token-or-oauth-access-token>
```

路径前缀使用 `/me/...`，或 `/users/<自己的邮箱>/...`；访问其他用户返回 403 `AccessDenied`。

OAuth token 端点：

- `POST {base_path}/oauth2/v2.0/token`（处理器依据路径后缀 `/oauth2/v2.0/token` 识别，不要求经过 Graph API 鉴权）
- `Content-Type: application/x-www-form-urlencoded`
- 支持 grant：
  - `grant_type=client_credentials&client_id=...&client_secret=...`（匹配 `auth.oauth.clients`）
  - `grant_type=password&username=...&password=...`（共享密码）
  - `grant_type=refresh_token&refresh_token=...`
- 成功：HTTP 200 JSON `{"token_type":"Bearer","expires_in":<秒>,"access_token":"...","refresh_token":"..."}`（client_credentials 无 refresh_token）。
- 失败：HTTP 401/400，OAuth 风格错误体 `{"error":"invalid_client|invalid_grant|unsupported_grant_type","error_description":"..."}`。
- `auth.oauth.enabled=false` 时不支持 token 签发；Bearer 头仍可用静态 token。

### 4.2 端点和行为

路径形如 `{base}/me/...` 或 `{base}/users/<self>/...`。文件夹 `id` 支持自定义 ID（`folder-*`）和标准别名：

- 标准文件夹内部/常用别名：`inbox`、`sent` / `sentitems`、`drafts`、`junk` / `junkemail`、`trash` / `deleteditems`。
- 返回的 folder DTO 字段：`id`、`displayName`、`parentFolderId`、`childFolderCount`、`totalItemCount`、`unreadItemCount`、`wellKnownFolderName`（标准文件夹）。

| 方法与路径 | 作用 |
|---|---|
| `GET /me/mailFolders` | 列出顶层文件夹（支持 `$select/$top/$skip/$count` 分页/投影；`$filter/$orderby` 不作用于文件夹快照）。 |
| `POST /me/mailFolders` | 创建文件夹；JSON `{displayName, parentFolderId?}`；返回 201 folder DTO。 |
| `GET /me/mailFolders/{id}` | 获取单个文件夹。 |
| `PATCH /me/mailFolders/{id}` | 仅支持 `displayName`；其他属性 400 `InvalidRequest`。 |
| `DELETE /me/mailFolders/{id}` | 删除空自定义文件夹，成功 204；标准/非空报错。 |
| `GET /me/mailFolders/{id}/childFolders` | 列出直接子文件夹。 |
| `GET /me/mailFolders/{id}/messages` | 列出文件夹内消息，支持 OData 查询和分页。 |
| `POST /me/mailFolders/{id}/messages` | 在该文件夹创建消息；请求字段 `subject`、`isDraft`（缺省 true）、`body.contentType/content`、`toRecipients[0].emailAddress.address`；正文写入为纯文本 MIME；拒绝头部控制字符。 |
| `GET /me/messages` | 列出所有文件夹中的消息。 |
| `POST /me/messages` | 在 Drafts 创建消息（支持同上字段）。 |
| `GET /me/messages/{id}` | 获取消息 DTO；支持 `$select` 投影。 |
| `PATCH /me/messages/{id}` | 仅支持 `{"isRead": true|false}`；不支持字段/非法值 400 `InvalidRequest`。 |
| `DELETE /me/messages/{id}` | 非 Trash 消息移入 Deleted Items；已在 Trash 则永久删除；成功 204。 |
| `GET /me/messages/{id}/$value` | 返回原始 MIME 字节（`application/octet-stream` + Content-Length，限速流式）。 |
| `GET /me/messages/{id}/attachments` | 返回附件元数据列表（`id`、`lastModifiedDateTime`、`contentType`、`size`、`name`、`isInline`；不含 `contentBytes`）。 |
| `GET /me/messages/{id}/attachments/{aid}` | 返回附件详情 JSON，含 base64 `contentBytes`（流式写出）；附件 ID 必须属于路径消息。 |
| `GET /me/messages/{id}/attachments/{aid}/$value` | 返回附件原始字节，Content-Type 为附件类型；限速流式。 |
| `POST /me/messages/{id}/move` | 请求 `{destinationId}`；移动后返回 201 新消息 DTO（新 ID），目标不存在 404 `ErrorFolderNotFound`；也支持文件夹作用域路径 `/mailFolders/{folder}/messages/{id}/move`。 |
| `GET /me/mailFolders/{id}/messages/delta` | 文件夹范围增量 delta。 |
| `GET /me/messages/delta` | 全用户消息范围增量 delta。 |
| `GET /me/mailFolders/delta` | 文件夹列表 delta 风格响应（当前返回当前文件夹快照 + deltaLink，不做完整文件夹变更历史追踪）。 |
| `POST {base}/$batch`（默认 `/v1.0/$batch`） | 批量请求，最多 20 个子请求；按顺序返回 `{id,status,headers,body}`；子请求可继承外层 Authorization；超过 20 返回 400 `InvalidRequest`。 |

消息 DTO 字段：`id`、`createdDateTime`、`lastModifiedDateTime`、`receivedDateTime`、`sentDateTime`、`subject`、`bodyPreview`、`importance`、`isRead`、`isDraft`、`hasAttachments`、`sender`、`from`、`toRecipients`、`ccRecipients`、`bccRecipients`、`replyTo`、`internetMessageId`、`internetMessageHeaders`、`body`、`uniqueBody`（不返回 `bodyPreviewText` 等额外非标准字段）。消息 `id` 和附件 `id` 为不透明 base64url 编码，包含文件夹/消息绑定信息；映射错误或跨路径返回 404 `ErrorItemNotFound`。

### 4.3 OData 查询参数

| 参数 | 支持情况 |
|---|---|
| `$top` | 默认 10，范围 1..1000；配合 `@odata.nextLink` 分页。 |
| `$skip` | >=0，仅普通列表允许；delta 查询禁止使用，返回 400。 |
| `$count` | `true`/`false`；列为列表响应加 `@odata.count`。 |
| `$select` | 逗号分隔字段；消息字段集见上，文件夹/子文件夹为文件夹字段集；返回总是包含 `id`；非法字段 400。 |
| `$orderby` | 支持 `receivedDateTime`、`createdDateTime`、`sentDateTime`，可选 `asc` / `desc`；按首个排序键排序。非法字段/方向 400。 |
| `$filter` | 支持字段：`receivedDateTime`、`createdDateTime`、`sentDateTime`（日期比较）、`isRead`、`isDraft`、`hasAttachments`（布尔 eq/ne）、`subject`、`from/emailAddress/address`、`sender/emailAddress/address`（eq/ne/gt/ge/lt/le、contains、startswith）。逻辑：`and`、`or`、`not`、括号；函数 `contains(field,'x')`、`startswith(field,'x')`；`endswith` 不支持。非法语法/字段/操作符 400。 |
| `$deltatoken` / `$skiptoken` | 由服务端在 `@odata.deltaLink` / `@odata.nextLink` 中给出；客户端原样跟随即可，非法/跨范围 400，过期 410 `SyncStateNotFound`。 |

### 4.4 Delta 语义

- 初次请求 `GET .../delta`（不带 token）：按当前邮件集合分页，返回 `value`、未结束时 `@odata.nextLink`，结束时 `@odata.deltaLink`（扫描游标）。
- 后续使用 `@odata.deltaLink` 请求：返回自上次游标后的 `mail_added`/`mail_updated` 投影、`mail_removed` 的 `{"id":...,"@removed":{"reason":"deleted"}}`、`mail_moved` 的源范围删除 + 目标范围创建（删除使用移动前旧 ID）。
- 支持与 `$top`、`$filter`、`$select` 组合；分页游标包含序号/偏移/作用域（文件夹 ID 或空），跨文件夹使用文件夹 delta token 返回 400。
- 日志窗口由 `mailbox.change_history` 控制；游标超窗返回 HTTP 410 `{"error":{"code":"SyncStateNotFound",...}}`。
- 变更日志序号在响应快照时原子捕获，避免并发写请求导致增量游标跳过变更。

### 4.5 Graph 错误格式与边界

统一 API 错误体：

```json
{"error":{"code":"InvalidRequest","message":"..."}}
```

常见状态码：`400 InvalidRequest`、`401 InvalidAuthenticationToken`、`403 AccessDenied`、`404 ErrorItemNotFound` / `ErrorFolderNotFound`、`410 SyncStateNotFound`、`413 RequestEntityTooLarge`（请求体超过 8 MiB）、`429 TooManyRequests`（注入错误，带 `Retry-After: 1`）。

已知边界：

- 只实现邮件/文件夹核心子集；不实现日历、联系人、Teams、附件上传会话、通知订阅、搜索、`$expand`、`$search` 等完整 Graph 能力。
- 创建消息只取第一个收件人并生成 `text/plain` 正文；`contentType` 仅作请求字段接收，正文统一写入纯文本 MIME。
- 消息列表/详情的 JSON 正文仍会完整构造正文（大正文会有内存峰值）；附件 `contentBytes`/`$value` 已流式输出。
- 文件夹 delta 端点目前是快照式响应，不追踪文件夹重命名/删除增量。
- `$orderby` 多字段仅按首个排序键生效。
- ID 跨文件夹校验：路径文件夹与消息所属文件夹不一致、附件 ID 与路径消息不一致时返回 404。

### 4.6 Graph 接入示例

```bash
# 1) 静态 token 直接访问
curl -H 'Authorization: Bearer alice-token' \
  http://127.0.0.1:9443/v1.0/me/mailFolders/inbox/messages

# 2) OAuth password grant 换 token
curl -sS -X POST \
  -H 'Content-Type: application/x-www-form-urlencoded' \
  --data 'grant_type=password&username=alice%40example.com&password=secret' \
  http://127.0.0.1:9443/v1.0/oauth2/v2.0/token
```

---

## 5. 跨协议共同限制与非目标

- 不连接真实 SMTP/Exchange/Azure AD，不持久化数据；进程退出或 `Shutdown` 后内存邮箱清空。
- 不实现完整 Exchange/Graph 协议、OWA/ActiveSync、日历/联系人/任务/共享邮箱/管理员命令。
- 邮件正文和附件由确定性生成器生成，支持 plain / multipart/alternative / multipart/mixed 三种 MIME 形态；传入 `APPEND`/创建请求的原始 MIME 会被解析保存。
- 故障注入是概率性的（除 0/1 外不可精确预测）；测试请使用 `0`/`1` 或范围/不变量断言。
- 项目面向本地/内网测试环境；空密码、静态 token、自签证书都是测试便利设计，不要直接暴露公网。

更多配置和故障语义见 [`configuration.md`](configuration.md)，测试覆盖见 [`testing.md`](testing.md)。
