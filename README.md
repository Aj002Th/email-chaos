# imap-chaos

一个进程、一个监听地址、只存在于内存里的 IMAP 服务。它给代收拉取和搬家迁移的稳定性测试用：提供大量存量邮件、运行中到达的新邮件，并按配置注入连接失败、读写停顿、命令错误和正文限速。进程退出后邮箱全部消失。

## 用法

```sh
make build
./imap-chaos -config config.json
```

`make build` 输出 `./imap-chaos`。`make test` 跑全部测试，`make clean` 删掉这个产物。也可以直接 `go run . -config config.json`。

`-config` 缺省时读取当前目录的 `config.json`。配置读不出来或字段不合法时，进程把原因写到标准错误，以状态码 2 退出，不会开始监听。`config.example.json` 是一份可直接修改的起点。

明文监听，没有 TLS。`auth_password` 为空时任何密码都能登录；非空时所有用户共用这一个密码。用户名区分大小写，每个用户名第一次登录时得到自己的 `INBOX`。

## 命令

服务器只在配置里声明 `IMAP4rev1`。所用的协议库还会自行加上 `AUTH=PLAIN`、`SASL-IR`、`LITERAL-`、`IDLE`、`ENABLE`、`UNSELECT`、`UTF8=ACCEPT`，这些不是本工具实现的扩展。`IDLE` 在客户端发送 `DONE` 之前不会返回；`APPEND` 会先要正文，收齐之后才回 `NO`。`NAMESPACE` 和 `MOVE` 回 `BAD`，因为库把它们当成未实现的扩展，而不是一条被拒绝的命令。

`SELECT` 和 `EXAMINE` 都不修改邮箱。`EXAMINE` 的完成码是 `READ-ONLY`。`SELECT` 的完成码仍是 `READ-WRITE`，这是库按命令名决定的，本工具改不了；写命令照样回 `NO`。`STORE` 只能增删 `\Seen`。`SEARCH` 支持 `ALL`、序号或 UID 范围，以及 `UNSEEN`，带了别的条件就回 `NO`。

| 命令 | 结果 | 做什么 |
|---|---|---|
| `CAPABILITY` | 实现 | 广告 `IMAP4rev1`，以及下面说明里库自行加上的能力 |
| `NOOP` | 实现 | 空操作；若有新信，在完成前附带 `* N EXISTS` |
| `LOGOUT` | 实现 | 正常结束连接 |
| `LOGIN` | 实现 | 校验共用密码，首次登录生成该用户的 `INBOX` |
| `LIST` | 实现 | 列出匹配的邮箱；只有 `INBOX` |
| `LSUB` | 实现 | 列出订阅的邮箱；默认订阅 `INBOX` |
| `SELECT` | 实现 | 只读打开 `INBOX` |
| `EXAMINE` | 实现 | 只读打开 `INBOX` |
| `STATUS` | 实现 | 返回 `MESSAGES`、`UIDNEXT`、`UIDVALIDITY`、`UNSEEN` |
| `SEARCH` | 实现 | 支持 `ALL`、序号范围、`UID` 范围和 `UNSEEN`。`UID` 前缀和 `SEARCH UID` 都按 UID 过滤 |
| `FETCH` | 实现 | 返回标记、日期、大小、信封、结构和正文 |
| `STORE` | 实现 | 只增删 `\Seen` |
| `UID` | 实现 | 前缀，作用于 `FETCH`、`SEARCH`、`STORE` |
| `CHECK` | 实现 | 空操作 |
| `STARTTLS` | `NO` | 不支持 |
| `AUTHENTICATE PLAIN` | 实现 | 库提供的 SASL。密码规则和 `LOGIN` 相同 |
| `ENABLE` | 部分 | 库接受 `UTF8=ACCEPT` 并改用原始 UTF-8。其余能力回 `BAD`。本工具没有 UTF-8 邮箱名 |
| `NAMESPACE` | `BAD` | 库把它当成未实现的扩展 |
| `CREATE` | `NO` | 不支持 |
| `DELETE` | `NO` | 不支持 |
| `RENAME` | `NO` | 不支持 |
| `SUBSCRIBE` | `NO` | 不支持 |
| `UNSUBSCRIBE` | `NO` | 不支持 |
| `APPEND` | `NO` | 库先收完正文，然后回 `NO`。信不会被保存 |
| `IDLE` | 挂起 | 库一直等到客户端发送 `DONE`，然后才结束。没有推送 |
| `CLOSE` | `NO` | 不删信，也不关闭邮箱 |
| `UNSELECT` | 实现 | 关闭当前邮箱，不删信。再次 `SELECT` 时库会先调它 |
| `EXPUNGE` | `NO` | 不支持 |
| `COPY` | `NO` | 不支持 |
| `MOVE` | `BAD` | 库把它当成未实现的扩展 |
| 表中没有的命令 | `BAD` | 不认识 |

`NOOP`、`LOGOUT`、`CHECK` 由协议库直接完成，不经过命令级的延迟、错误、重置和关闭。这些故障作用在 `LOGIN` 之后进入会话的命令上，例如 `LIST`、`SELECT`、`FETCH`。`LOGIN` 本身会受到重置和关闭，但不受命令延迟和命令错误率影响。

新信不会在命令之间主动推送。已 `SELECT` 该邮箱的连接，在它的下一条命令完成前收到一条 `* N EXISTS`。

## 配置

所有概率都是 0 到 1 的闭区间。0 是从不，1 是总是。每次机会独立掷骰，不设种子，所以同样的配置跑两次，故障出现的位置不同。测试时只有 0 和 1 的结果是可断言的。

| 字段 | 作用 |
|---|---|
| `listen_addr` | 监听地址，默认 `0.0.0.0:1143` |
| `auth_password` | 共用密码。空字符串表示不校验 |
| `pre_auth_connect.reject_rate` | 接受连接后立即关闭，不发问候 |
| `connect.reject_rate` | 问候发出后、第一条命令读到前，发 `* BYE` 并关闭。每条连接只掷一次 |
| `network.reset_rate` | 每条进入会话的命令，以及正文的每个分段，按此概率发 TCP 重置 |
| `network.close_rate` | 同样的时机，先写 `* BYE` 再正常关闭。和重置同时命中时重置优先 |
| `network.read_hang_min_ms`、`read_hang_max_ms` | 每次读取前等待这么多毫秒 |
| `network.write_hang_min_ms`、`write_hang_max_ms` | 正文每个分段写出前等待这么多毫秒 |
| `command.delay_min_ms`、`delay_max_ms` | 登录之后每条会话命令先等待这么多毫秒 |
| `command.error_rate` | 登录之后每条会话命令按此概率直接回 `NO` |
| `body_transfer.bytes_per_sec` | 每个连接写出正文的速率。0 表示不限 |
| `body_transfer.chunk_min_bytes`、`chunk_max_bytes` | 正文每次写出的字节数 |
| `new_mail.rate` | 每个已登录用户平均每秒新增的封数。0 表示不产生 |
| `new_mail.mail_size_min`、`mail_size_max` | 新信的大小 |
| `new_mail.burst_probability` | 到点时一次产生 2 到 10 封的概率，否则产生 1 封 |
| `initial_mail.mail_size_min`、`mail_size_max` | 存量信的大小 |
| `initial_mail.buckets` | 按 `weight` 抽一个桶，再在 `min_count` 和 `max_count` 之间取存量封数 |

正文不占内存。`FETCH` 时按 UID 和大小生成，同一封信每次得到相同的字节，字节数等于记录的大小。
