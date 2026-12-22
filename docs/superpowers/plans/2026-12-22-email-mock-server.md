# 邮件模拟测试服务端（mail-chaos）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 按 `docs/superpowers/specs/2026-12-22-email-mock-server-design.md` 用 Go 从零实现单二进制、内存态、同时支持 IMAP / EWS / Graph 且带配置驱动故障注入的 `mail-chaos`。

**Architecture:** 共享 `internal/core` 邮箱内核（身份与令牌、邮箱/文件夹/邮件元数据、增量日志、确定性流式 MIME 生成、新邮件调度）+ 三个协议适配器（IMAP、EWS、Graph）+ 独立 `internal/fault` 故障层 + `internal/server` 聚合运行时与可选管理端口。`master` 视为全新项目：Task 1 删除旧 `feature/imap-chaos` 的 `imap-chaos` 代码，保留该分支作为参考。

**Tech Stack:** Go 1.25；`github.com/emersion/go-imap/v2 v2.0.0-beta.8`（本地最小补丁 fork 支持 `ID`）；`github.com/emersion/go-message v0.18.2`；`github.com/emersion/go-sasl`；`golang.org/x/crypto`（md4）；`golang.org/x/time/rate`；`gopkg.in/yaml.v3`；标准库 `net/http`、`encoding/xml`、`encoding/json`、`log/slog`、`testing`。

**Spec:** `docs/superpowers/specs/2026-12-22-email-mock-server-design.md`

**Test Design:** `docs/superpowers/specs/2026-12-22-email-mock-server-test-design.md`（测试分层、矩阵、夹具、E2E 场景与质量门禁，所有 task 的测试须符合此文档）

## Global Constraints

- 模块名 `mail-chaos`，可执行文件 `mail-chaos`，入口 `cmd/mail-chaos/`。
- 不得引入 `ksogit.kingsoft.net` 或其他私有仓库依赖；`go list -m all` 只能出现标准库与开源模块（含本地 `third_party/go-imap` 替换）。
- 内存态：无数据库、无持久化邮箱文件；进程退出数据清空。邮件正文/附件不得整封驻留内存，只有客户端 APPEND/创建写入的原始邮件字节例外。
- 所有概率 ∈ `[0,1]`；概率 0 从不触发、概率 1 总是触发；测试不得依赖随机序列。
- 退出码：0 正常，1 运行期错误，2 配置/用法错误。
- 配置文件为 YAML，未知字段报错，错误聚合输出全部路径；`-config` 缺省 `config.yaml`。
- CLI 日志不得输出密码与令牌原文；TLS `auto` 启动日志打印 SHA-256 指纹。
- 每个 task 完成后必须通过该 task 的测试与 `go test ./...` 再提交；提交信息用英文短句。
- **Git 工作流**：所有开发改动只做本地 commit，不自动 `git push` 到 GitHub；只有用户明确要求时才 push。
- 目录以 spec 第 2.2 节为准，另增加 `internal/metrics/` 共享计数器和 `third_party/go-imap/` 本地补丁 fork。

## Test Architecture

完整测试设计见 `docs/superpowers/specs/2026-12-22-email-mock-server-test-design.md`；本计划中每个 task 的测试步骤是它的可执行子集，Task 18/19 补齐黑盒 E2E 与测试基础设施。

- **单元测试**：各包 `*_test.go` 表驱动/性质测试；覆盖配置每个校验规则、messagegen 精确大小与随机访问、邮箱 UID/稀疏存储/并发、身份/令牌/NTLMv2、调度器、fault、changes、tlsutil、metrics；测试只对 0/1 概率断言，注入确定性时钟/RNG；`-race`。
- **协议契约测试**：进程内真实 TCP/HTTP listener；IMAP 用 `go-imap/v2/imapclient` + 原始 TCP 脚本；EWS 用 `testdata/*.xml` 真实形态 SOAP 夹具（SOAP1.1/1.2、Basic/NTLM/Bearer、所有操作/错误/同步/流式）；Graph 用独立 HTTP client 验证每个端点、OData 查询、delta、batch、OAuth、错误体；协议测试不复用服务端编解码器解析响应。
- **跨协议集成测试**：同一封邮件三协议读到的 MIME 字节与大小一致；flags/移动/复制/删除/文件夹 CRUD 三协议状态即时一致；三路事件（IDLE/GetEvents/delta）均收到新邮件；并发下无竞态。
- **黑盒 E2E（Task 18，`//go:build e2e`）**：编译并启动真实 `mail-chaos serve` 子进程；写临时 YAML 配置，轮询就绪，独立客户端通过 TCP/HTTP 访问；覆盖三协议 smoke、CLI 退出码、认证/TLS 矩阵、跨协议生命周期、同步事件、热加载、优雅关闭、故障矩阵、管理端口/日志脱敏、并发客户端。
- **测试基础设施（Task 18/19）**：`tests/e2e` 独立 harness + clients，`internal/testutil` 公共夹具（临时配置、等待轮询、原始 TCP、TLS、golden）；fake clock/RNG 只在需要确定性处注入；E2E 只通过配置和网络驱动，不 import 协议实现。
- **负面与模糊（Task 19）**：`FuzzMessagegenParseRaw`、`FuzzGraphFilter`、`FuzzEWSSOAPAction`、`FuzzIMAPCommand` 种子语料随 `go test ./...` 运行；资源上限/畸形请求/附件名注入/订阅清理/goroutine 泄漏测试。
- **门禁**：`make test`（`go test ./... -race`）、`make test-e2e`、`make test-fuzz`、`make test-bench`、`make coverage`、`make check`（含 `go vet` 与私有依赖扫描）；时间断言留余量、轮询带截止、禁止 sleep 掩盖 flake。

## Review Focus

- **拒绝/慢问候在真实连接上的字节与耗时**：`pre_auth_connect` 命中时审计端必须观察到 0 字节且连接关闭；`slow_greeting` 最少延迟 `min_ms` 后才出现首字节（IMAP 问候、TLS 首字节或明文 HTTP 首个响应）。测试落在 Task 9 的 `TestListenerPreAuthRejectNoBytes` / `TestConnSlowGreetingBeforeFirstWrite`，并在 Task 17 对三协议各跑一次。
- **精确字节数与随机访问一致**：`messagegen` 生成邮件总长度必须严格等于 `Spec.Size`（包括极小尺寸回退与附件变体），按任意 offset 分段 `ReadAt` 拼起来等于整封字节。测试落在 Task 5 的 `TestGeneratedSizeExact` / `TestGeneratedReadAtMatchesFull`。
- **UID/EXPUNGE 与并发安全**：删除/移动后剩余邮件的序号重排、UIDNext 不复用、UIDValidity 稳定，`-race` 下协议并发访问不丢更新。测试落在 Task 6 的 `TestExpungeRenumbersUIDs` / `TestUIDNextNeverReused` 与 Task 17 的 race 全量测试。
- **同步游标过期信号**：历史窗口被截断后，EWS `SyncFolderItems` 必须返回 `ErrorInvalidSyncStateData`，Graph delta 必须 HTTP 410 `SyncStateNotFound`，不能静默返回空增量。测试落在 Task 4 的 `TestJournalSinceExpired`、Task 13 的 `TestEWSSyncStateExpired`、Task 15 的 `TestGraphDeltaExpired`。
- **热加载与优雅退出**：非法配置重载后旧配置继续服务；监听地址/TLS 变更被忽略并告警；挂起中的连接在 `Shutdown` 超时内取消关闭。测试落在 Task 2 的 `TestStoreReloadInvalidKeepsOld` / `TestReloadIgnoresStartupFixedFields`，及 Task 16 的 `TestShutdownCancelsHangingConnections`。

---

### Task 1: 清空旧实现，建立新模块与 CLI 骨架

**Files:**
- Delete: `main.go`, `main_test.go`, `config.example.json`, `Makefile`, `README.md`, `go.mod`, `go.sum`, `internal/chaos/`, `internal/config/`, `internal/imap/`, `internal/message/`, `internal/store/`
- Create: `go.mod`, `.gitignore`, `Makefile`, `README.md`, `cmd/mail-chaos/main.go`, `cmd/mail-chaos/main_test.go`

**Interfaces:**
- Produces: `func Run(args []string, stdout, stderr io.Writer) int`（`package main`）以及 `const version = "dev"`；`Run([]string{"version"}, ...)` 输出包含 `mail-chaos` 与版本号；未知子命令向 stderr 打印用法并返回 2。

- [ ] **Step 1: 删除旧实现并建立新 `go.mod`**

删除上述旧文件/目录；`go.mod` 写入：

```go
module mail-chaos

go 1.25

require (
	github.com/emersion/go-imap/v2 v2.0.0-beta.8
	github.com/emersion/go-message v0.18.2
	github.com/emersion/go-sasl v0.0.0-20241020182733-b788ff22d5a6
	golang.org/x/crypto v0.9.0
	golang.org/x/time v0.15.0
	gopkg.in/yaml.v3 v3.0.1
)
```

`.gitignore` 包含 `/mail-chaos`、`*.test`、`*.out`、`coverage.*`、`config.yaml`、`*.local.yaml`、`.env*`、`*.pem`、`*.key`（不要把 `docs/superpowers/` 重新加入忽略；spec 已跟踪）。`Makefile` 提供 `build`（`CGO_ENABLED=0 go build -o mail-chaos ./cmd/mail-chaos`）、`test`、`vet`、`race`（`go test -race ./...`）。

- [ ] **Step 2: 写 CLI 骨架测试（先失败）**

`cmd/mail-chaos/main_test.go`：

```go
func TestRunVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run([]string{"version"}, &out, &errOut); code != 0 { t.Fatalf("code=%d err=%s", code, errOut.String()) }
	if !strings.Contains(out.String(), "mail-chaos") { t.Fatalf("got %q", out.String()) }
}
func TestRunUnknownCommandExit2(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run([]string{"nope"}, &out, &errOut); code != 2 { t.Fatalf("code=%d", code) }
}
```

- [ ] **Step 3: 运行测试确认失败**

Run: `go test ./cmd/mail-chaos -run TestRun`；Expected: FAIL（`Run` 未定义）。

- [ ] **Step 4: 实现 CLI 骨架**

`cmd/mail-chaos/main.go`：`main()` 调用 `os.Exit(Run(os.Args[1:], os.Stdout, os.Stderr))`；`Run` 分发 `version`（输出 `mail-chaos dev\n`）、`serve` / `validate` / `profile`（暂打印 `not implemented` 到 stderr 返回 1，Task 16 接通）、无参数默认等价 `serve`、未知命令打印 `usage: mail-chaos [serve|validate|profile|version]` 返回 2。创建初始 `README.md`（项目名与 spec 路径）。

- [ ] **Step 5: 跑测试并提交**

Run: `go test ./... && go vet ./...`；Expected: PASS。`git add -A && git commit -m "Start fresh mail-chaos module"`。

---

### Task 2: YAML 配置、默认值、深层合并、校验与热加载

**Files:**
- Create: `internal/config/config.go`, `defaults.go`, `load.go`, `merge.go`, `validate.go`, `store.go`, `config_test.go`, `store_test.go`

**Interfaces:**
- Produces:
```go
type Config struct { Log LogConfig; Admin AdminConfig; Auth AuthConfig; Protocols ProtocolsConfig; Mailbox MailboxConfig; Defaults Profile; ShutdownTimeout time.Duration }
type LogConfig struct { Level, Format string }
type AdminConfig struct { ListenAddr string }
type AuthConfig struct { Password string; BearerTokens []BearerToken; OAuth OAuthConfig }
type BearerToken struct { Token, User string }
type OAuthConfig struct { Enabled bool; Clients []OAuthClient; TokenTTL time.Duration }
type OAuthClient struct { ClientID, ClientSecret, User string }
type ProtocolsConfig struct { IMAP IMAPConfig; EWS EWSConfig; Graph GraphConfig }
type IMAPConfig struct { ListenAddr, ImplicitTLSListenAddr string; StartTLS bool; TLS TLSConfig }
type EWSConfig struct { ListenAddr, Path, ExchangeVersion string; TLS TLSConfig }
type GraphConfig struct { ListenAddr, BasePath string; TLS TLSConfig }
type TLSConfig struct { Mode, CertFile, KeyFile string }
type MailboxConfig struct { ChangeHistory int }
type Profile struct { PreAuthConnect EndpointFault; Connect EndpointFault; Network Network; Command Command; BodyTransfer BodyTransfer; NewMail NewMail; InitialMail InitialMail }
type EndpointFault struct { RejectRate float64; SlowGreetingMinMs, SlowGreetingMaxMs int }
type Network struct { ResetRate, CloseRate float64; ReadHangMinMs, ReadHangMaxMs, WriteHangMinMs, WriteHangMaxMs int }
type Command struct { DelayMinMs, DelayMaxMs int; ErrorRate float64 }
type BodyTransfer struct { BytesPerSec, ChunkMinBytes, ChunkMaxBytes int }
type NewMail struct { Rate float64; MailSizeMin, MailSizeMax int; BurstProbability float64; MinVirtualUsers int }
type InitialMail struct { MailSizeMin, MailSizeMax int; Buckets []Bucket }
type Bucket struct { MinCount, MaxCount, Weight int }
type ValidationError struct { Problems []string }
func (e *ValidationError) Error() string
func Load(path string) (Config, error)
func LoadBytes(data []byte) (Config, error)
func (c Config) EffectiveProfile(domain string) Profile
type Store struct { /* unexported */ }
func NewStore(path string, logger *slog.Logger) (*Store, error)
func (s *Store) Current() Config
func (s *Store) ProfileFor(domain string) Profile
func (s *Store) Reload() error
func (s *Store) Watch(ctx context.Context)
```
- `Config`/`Profile` 等所有类型带 `yaml` tag，键名与 spec 5.2 一致，`yaml.Marshal(Profile)` 输出可直接写回的字段名。
- YAML 顶层键固定：`log`, `admin`, `auth`, `protocols`, `mailbox`, `defaults`, `domains`, `shutdown_timeout`。`domains` 键规范化为小写去空白；`profile` 为部分字段覆盖；`buckets` 一旦在覆盖中出现就整体替换默认列表。
- 默认值：`log.level=info`、`log.format=text`、`admin.listen_addr=""`、`auth.password=""`、`oauth.enabled=true`、`oauth.token_ttl=1h`、IMAP `0.0.0.0:1143`/`starttls=true`/TLS `auto`、EWS `0.0.0.0:8443`/`/EWS/Exchange.asmx`/`Exchange2016`/TLS `auto`、Graph `0.0.0.0:9443`/`/v1.0`/TLS `auto`、`mailbox.change_history=1000`、`shutdown_timeout=5s`；Profile 默认值取 spec 5.2 示例（`new_mail.min_virtual_users=100`、`initial_mail` 单桶 `3000..20000 weight 100`、`chunk 1024..16384`）。
- 校验（聚合报错到 `ValidationError.Problems`，每项含字段路径）：概率范围；min≤max 且非负；`bytes_per_sec>0` 时 `chunk_min_bytes>0 && chunk_min<=chunk_max`，为 0 时允许 chunk 都为 0；权重>0；`min_count<=max_count`；effective profile 的 `buckets` 非空；`min_virtual_users>=0`；非空协议地址/管理地址合法 `host:port`；`path`/`base_path` 以 `/` 开头；`tls.mode ∈ off|auto|files`；`files` 模式证书/私钥存在且 `tls.LoadX509KeyPair` 可解析；`log.level ∈ debug|info|warn|error`；`log.format ∈ text|json`；`token_ttl>0`；OAuth client `client_id` 非空且不重复；`shutdown_timeout>0`；`mailbox.change_history>=1`；重复域名报错。

- [ ] **Step 1: 写配置测试（先失败）**

`config_test.go` 至少包含：
```go
func TestLoadDefaults(t *testing.T) // LoadBytes([]byte("{}")) -> IMAP 0.0.0.0:1143, EWS path /EWS/Exchange.asmx, Graph base /v1.0, change_history 1000, shutdown 5s, new_mail.min_virtual_users 100
func TestDomainMergeDeep(t *testing.T) // defaults.network.reset_rate=0.2 + domains[" Example.COM "].profile.network.close_rate=0.5 => EffectiveProfile("example.com") 保留 reset_rate=0.2 且 close_rate=0.5；ProfileFor("other.com") 的 close_rate=0
func TestBucketsReplace(t *testing.T) // 覆盖 buckets 后整体替换
func TestValidationAggregates(t *testing.T) // 同时给 probability=1.5、min>max、buckets=[]、bad tls.mode、bad log.level；错误字符串同时包含每个字段路径
func TestUnknownFieldRejected(t *testing.T) // 顶层/嵌套未知键都报错
```
`store_test.go`：`TestStoreReloadChangesProfile`（改文件 `network.reset_rate 0->0.3` 后 `Reload` 成功、`ProfileFor` 反映）；`TestStoreReloadInvalidKeepsOld`（写坏 YAML/非法概率后 `Reload` 报错且旧 Profile 不变）；`TestReloadIgnoresStartupFixedFields`（改 `protocols.imap.listen_addr` 并改 `defaults.network.reset_rate`：地址保持旧值、reset_rate 变为新值）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/config`；Expected: FAIL（包/API 不存在）。

- [ ] **Step 3: 实现配置包**

用严格 `yaml.Decoder.KnownFields(true)` 解析到带指针字段的 raw 结构以区分“未给”与“给零值”；`applyPatch` 只覆盖出现的字段；`LoadBytes` 调 `validate` 并返回 `*ValidationError`；`NewStore` 加载初始配置并保存绝对路径；`Reload` 在文件内容哈希/mtime 变化时完整 parse+validate 后原子 `atomic.Pointer[Config]` 替换，并对启动期固定字段（所有监听地址、TLS 配置/证书路径、admin 地址）保留旧值并通过 logger `Warn` 记录忽略原因；`Watch` 每秒 tick 调 `Reload`，`ctx.Done()` 退出。

- [ ] **Step 4: 运行测试并提交**

Run: `go test ./internal/config -v && go vet ./internal/config`；Expected: PASS。`git add internal/config && git commit -m "Load, merge, validate and hot-reload YAML config"`。

---

### Task 3: TLS 工具与共享指标 Registry

**Files:**
- Create: `internal/tlsutil/tlsutil.go`, `tlsutil_test.go`, `internal/metrics/metrics.go`, `metrics_test.go`

**Interfaces:**
- `tlsutil`:
```go
func Setup(cfg config.TLSConfig, hosts []string) (*tls.Config, string, error) // cert nil, fingerprint "" for mode off
func Fingerprint(cert *x509.Certificate) string // uppercase hex bytes joined by ':'
```
- `metrics`:
```go
type Registry struct { /* unexported atomics/maps */ }
func New() *Registry
func (r *Registry) IncActive(protocol string, delta int)
func (r *Registry) IncCommand(protocol, result string) // result: ok | error | injected_error
func (r *Registry) IncFault(protocol, kind string)     // kind: pre_auth_reject | connect_reject | reset | close | command_error
func (r *Registry) IncGenerated(domain string)
func (r *Registry) SetUsers(n int)
func (r *Registry) AddMessages(folderKind string, delta int)
func (r *Registry) WritePrometheus(w io.Writer)
```
- Prometheus 指标名固定：`mailchaos_active_connections{protocol}`、`mailchaos_commands_total{protocol,result}`、`mailchaos_fault_injections_total{protocol,kind}`、`mailchaos_generated_mails_total{domain}`、`mailchaos_users`、`mailchaos_messages{mailbox_type}`。所有方法对 nil `*Registry` 安全（或调用方保证非 nil；实现内部支持 nil receiver 更稳）。

- [ ] **Step 1: 写测试（先失败）**

`tlsutil_test.go`：`TestSetupAutoCert`（`Setup(TLSConfig{Mode:"auto"}, []string{"localhost"})` 返回非空 `tls.Config` 与非空指纹；用返回证书验证 `localhost`/`127.0.0.1`/`::1` 可握手；`Fingerprint` 输出 32 组十六进制）；`TestSetupFilesMissingFails`；`TestSetupOffNil`。
`metrics_test.go`：`TestPrometheusOutput`（调用各方法后 `WritePrometheus` 输出包含 6 类指标名、`protocol="imap"`、`mailchaos_active_connections{protocol="imap"} 2` 等；`IncActive -1` 后变 1）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/tlsutil ./internal/metrics`；Expected: FAIL。

- [ ] **Step 3: 实现**

`tlsutil.Setup`：off 返回 `(nil,"",nil)`；auto 用 `rsa.GenerateKey(rand.Reader,2048)` 生成自签证书（`NotBefore now-1h`、`NotAfter now+365d`、KeyUsage DigitalSignature|KeyEncipherment、ExtKeyUsage ServerAuth、DNSNames `localhost`+hosts、IPAddresses `127.0.0.1`/`::1`）；files 用 `tls.LoadX509KeyPair`；都返回 `tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}` 与叶子证书指纹。`metrics` 用 mutex + map 计数即可，输出前排序保证确定性；counter 格式为 `name{labels} value` 与 `# TYPE` 行。

- [ ] **Step 4: 提交**

Run: `go test ./internal/tlsutil ./internal/metrics`；Expected: PASS。`git add internal/tlsutil internal/metrics && git commit -m "Add TLS certificate utility and metrics registry"`。

---

### Task 4: 有序变更日志、窗口与订阅

**Files:**
- Create: `internal/changes/journal.go`, `journal_test.go`

**Interfaces:**
```go
type Kind string
const (
	MailAdded Kind = "mail_added"
	MailUpdated Kind = "mail_updated"
	MailRemoved Kind = "mail_removed"
	MailMoved Kind = "mail_moved"
	FolderChanged Kind = "folder_changed"
)
type Entry struct {
	Seq uint64
	Kind Kind
	FolderID string
	MessageID uint64
	UID uint32
	OldFolderID string
	OldUID uint32
	Version uint64
	Flags uint32
	FolderOp string // created | renamed | deleted; only FolderChanged
}
type Journal struct { /* unexported */ }
func NewJournal(limit int) *Journal
func (j *Journal) Append(entry Entry) Entry // 分配 j.nextSeq（从 1 递增），裁剪保留最近 limit 条
func (j *Journal) Since(seq uint64) ([]Entry, bool) // 返回 Seq > seq 的条目；seq 早于窗口起点返回 ok=false
func (j *Journal) CurrentSeq() uint64
func (j *Journal) Subscribe(buffer int) (<-chan Entry, func()) // 非阻塞投递，慢消费者丢弃事件；cancel 关闭 channel 并退订
func (j *Journal) SetLimit(limit int) // 缩小窗口立即裁剪
```
- 窗口语义：保留的条目数为 `limit`；`Since(seq)` 的 `ok=true` 当且仅当 `seq >= oldestRetainedSeq-1`（无条目时任何 seq 都 ok 且返回空）。

- [ ] **Step 1: 写测试（先失败）**

`journal_test.go`：`TestJournalAssignsMonotonicSeq`（Append 三次返回 Seq 1,2,3；Since(1) 返回 Seq 2,3）；`TestJournalTrimsWindow`（limit=3，append 5 条后 `Since(0)` 返回空、ok=false；`Since(2)` 返回 Seq 3,4,5、ok=true）；`TestJournalSubscribeDropSlowConsumer`（buffer=1，不消费连续 Append 5 条，cancel 后 channel 关闭且不阻塞 Append）；`TestJournalSetLimit`。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/changes`；Expected: FAIL。

- [ ] **Step 3: 实现并提交**

实现 mutex 保护的 ring/slice + subscriber set；Append 在锁内递增序号并复制到订阅者 channel（满则跳过）。Run: `go test ./internal/changes && go vet ./internal/changes`；Expected: PASS。`git add internal/changes && git commit -m "Add bounded change journal with subscriptions"`。

---

### Task 5: 确定性流式邮件生成器与原始 MIME 视图

**Files:**
- Create: `internal/core/messagegen/messagegen.go`, `generate.go`, `raw.go`, `messagegen_test.go`

**Interfaces:**
```go
type Spec struct {
	UserSeed uint64
	MessageSeed uint64
	Size int64
	Date time.Time
	From string // sender email
	To string   // recipient email
}
type Envelope struct { Date time.Time; Subject, From, To, MessageID string }
type Part struct {
	Path []int
	ContentType, Charset, Encoding, Disposition, Filename string
	HeaderStart, HeaderLen, BodyStart, BodyLen int64
	Children []*Part
}
type Attachment struct { ID, Name, ContentType string; Size int64; Part *Part }
type Message interface {
	Size() int64
	ReadAt(p []byte, off int64) (int, error)
	Envelope() Envelope
	Structure() *Part
	Attachments() []Attachment
	Preview() string
}
func Generate(spec Spec) Message
func ParseRaw(raw []byte) (Message, error)
```
- `Generate` 结果确定性：同 `Spec` 任意次 `ReadAt` 返回完全相同字节；`Size()` 严格等于 `spec.Size`（若 `Size<1` 先按 1 归一化）；总字节数必须精确，内部用 header/body/part 段布局 + 可打印字符填充。按 `MessageSeed % 3` 选结构：0 纯文本 `text/plain`；1 `multipart/alternative`（text/plain + text/html）；2 `multipart/mixed`（text/plain 正文 + 1 个确定性附件，附件名 `attachment-<seed>.bin`，`Content-Disposition: attachment`，`Content-Transfer-Encoding: 7bit`/`8bit` 且 BodyLen 等于 Attachment.Size）。小尺寸不足以容纳所选骨架时回退为最小纯文本骨架并截断填充使总长精确等于目标（测试 1..2048 边界）。
- 头部使用 `Date`（RFC1123Z、与 `spec.Date` 一致）、`Message-ID`、`From`、`To`、`Subject`（纯 ASCII，包含 seed 十进制）；使用 `\r\n` 行尾。`Preview()` 返回正文前 120 字节（无正文返回空）。`Envelope()` 的 Date/Subject/From/To/MessageID 与头部一致。
- `ParseRaw`：复制 `raw` 后基于 `net/mail`/`go-message` 递归解析 MIME 结构，填充 `Part`/`Attachments`/`Envelope`/`Preview`，`ReadAt` 读取原始字节；无 MIME 头时按 `text/plain` 单部分处理。

- [ ] **Step 1: 写测试（先失败）**

`messagegen_test.go`：
- `TestGeneratedSizeExact`：对 `Size` 取 `1, 100, 1024, 4096, 65536, 1<<20`，循环 20 个 seed，断言 `msg.Size()==size` 且 `ReadAt` 累计字节数等于 size。
- `TestGeneratedDeterministic`：同 Spec 两次 Generate 全文相同；不同 MessageSeed 不同。
- `TestGeneratedReadAtMatchesFull`：整封一次读 vs 用 1/7/1024 字节 chunk 从各 offset 读；`off<0`、`off>=size` 返回 `io.EOF`/`io.ErrUnexpectedEOF` 行为正确（`ReadAt` 按 `io.ReaderAt` 契约）。
- `TestThreeVariantsParsable`：在 seed 1..100 中找到三种根 ContentType，分别用 `net/mail.ReadMessage` 解析；multipart 子部分数量正确；mixed 附件名/大小与 `Attachments()` 一致且 `ReadAt` 附件 BodyStart..BodyStart+BodyLen 长度等于 `Size`。
- `TestEnvelopePreviewConsistent`：Envelope 字段与解析后的 header 一致；Preview 是正文前缀。
- `TestParseRawRoundTrip`：`ParseRaw(Generate(...).fullBytes())` 的 size/headers/attachments/ReadAt 与原邮件一致；无效输入（空字节）返回非错误且 size=1? 或定义：空 raw 返回 error `messagegen: empty message` 并测试。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/core/messagegen`；Expected: FAIL。

- [ ] **Step 3: 实现**

内部 `generated` 实现保存 `Spec` + `layout`（`segments []segment`，每个 `segment` 有 start、length、kind、seed/header bytes）；`ReadAt` 只填充请求区间，正文填充用基于 `(userSeed, messageSeed, partIndex, offset)` 的确定性 xorshift/PCG（不分配整封）；`Structure()` 懒构造并缓存。`raw` 类型实现同一接口；`ParseRaw` 用 `go-message` 遍历实体并记录 header/body 原始偏移。提供测试辅助 `fullBytes(t, msg)`。

- [ ] **Step 4: 提交**

Run: `go test ./internal/core/messagegen`；Expected: PASS。`git add internal/core/messagegen && git commit -m "Add deterministic streaming MIME generator"`。

---

### Task 6: 邮箱内核：用户、文件夹、邮件元数据、稀疏存量与变更发射

**Files:**
- Create: `internal/core/mailbox/store.go`, `user.go`, `folders.go`, `messages.go`, `sparse.go`, `mailbox_test.go`

**Interfaces:**
```go
type FolderKind string
const (FolderInbox FolderKind="inbox"; FolderSent="sent"; FolderDrafts="drafts"; FolderJunk="junk"; FolderTrash="trash"; FolderCustom="custom")
type Flags uint8
const (FlagSeen Flags=1<<iota; FlagAnswered; FlagFlagged; FlagDraft; FlagDeleted)
type Folder struct { ID string; Kind FolderKind; Name, ParentID string; UIDValidity, UIDNext uint32 }
type FolderCounts struct { Messages, Unseen, Deleted, Recent int; Size int64; UIDNext, UIDValidity uint32 }
type MessageID uint64
type MessageMeta struct {
	ID MessageID; FolderID string; UID uint32; Flags Flags; InternalDate time.Time; Size int64; Version uint64
	Envelope messagegen.Envelope; HasAttachments bool
}
var ErrNotFound, ErrFolderNotFound, ErrFolderNotEmpty, ErrStandardFolder, ErrFolderExists, ErrInvalidName error // 用 errors.New
type Store struct { /* unexported */ }
func NewStore(cfg *config.Store, clock func() time.Time, obs *metrics.Registry) *Store
func (s *Store) GetOrCreate(email string) *User
func (s *Store) Lookup(email string) (*User, bool)
func (s *Store) Users() []*User
func (s *Store) ProfileFor(domain string) config.Profile // 委托 cfg.ProfileFor

type User struct { /* unexported */ }
func (u *User) Email() string
func (u *User) Domain() string
func (u *User) Profile() config.Profile // 每次读取 cfg 最新生效 Profile
func (u *User) Journal() *changes.Journal
func (u *User) Folders() []Folder
func (u *User) Folder(id string) (Folder, bool)
func (u *User) StandardFolder(kind FolderKind) (Folder, bool)
func (u *User) CreateFolder(name, parentID string) (Folder, error)
func (u *User) RenameFolder(id, name string) error
func (u *User) DeleteFolder(id string) error
func (u *User) Counts(folderID string) (FolderCounts, error)
func (u *User) Iterate(folderID string, fn func(MessageMeta) bool) error // 按 UID 升序
func (u *User) MessageByID(id MessageID) (MessageMeta, messagegen.Message, error)
func (u *User) MessageByUID(folderID string, uid uint32) (MessageMeta, messagegen.Message, error)
func (u *User) Append(folderID string, flags Flags, date time.Time, content messagegen.Message) (MessageMeta, error)
func (u *User) AddGeneratedInbox(size int64, date time.Time) (MessageMeta, error)
func (u *User) SetFlags(folderID string, uid uint32, flags Flags) (MessageMeta, error)
func (u *User) MoveMessage(folderID string, uid uint32, destFolderID string) (MessageMeta, error)
func (u *User) CopyMessage(folderID string, uid uint32, destFolderID string) (MessageMeta, error)
func (u *User) DeleteMessage(folderID string, uid uint32) error // 硬删除
func (u *User) Expunge(folderID string, uids []uint32) ([]uint32, error) // 删除该文件夹中 FlagDeleted 且（uids==nil 或 UID 在 uids 中）的邮件，返回被删 UID 升序
```
- 邮箱地址规范化为 `strings.ToLower(strings.TrimSpace(email))`；用户创建时生成确定性 `userSeed`（`sha256(email)` 前 8 字节），初始化 5 个标准文件夹（ID 稳定字符串 `inbox/sent/drafts/junk/trash`；标准文件夹名称按 spec 3.2 映射由协议层做，Folder.Name 对标准文件夹存协议无关默认名或空）；INBOX `UIDValidity = hash|1`、`UIDNext = count+1`；按 Profile 的 `initial_mail.buckets` 权重和确定性 RNG（PCG seeded by userSeed）抽数量，邮件元数据不逐封分配：稀疏覆盖层 + 运行时追加切片。`Iterate` 对初始邮件按 `(userSeed, folderID, uid)` 推导 size/seed/date/envelope/attachments；日期从 `createdAt-730d` 到 `createdAt` 单调不减，大小均匀落在配置范围；修改 flags 进入稀疏 override；删除/移动写 tombstone；`Append`/`AddGeneratedInbox`/`CopyMessage` 目标文件夹分配新 UID 并进入追加切片（`AddGeneratedInbox` 用新 MessageSeed + 当前 Profile 的 `new_mail.mail_size_*` 范围生成 content；`Append` 直接存 content 引用）。每个变更按 spec 追加到 `Journal`（`MailAdded`/`MailUpdated`/`MailRemoved`/`MailMoved`/`FolderChanged`），并在每次变更前把 Journal limit 同步为 `cfg.Current().Mailbox.ChangeHistory`。
- 语义：`CreateFolder` 要求名称非空且不含 `/`、父存在、同父下不重名；`RenameFolder` 只允许自定义文件夹且同父不重名；`DeleteFolder` 只允许自定义、无子文件夹且无邮件；移动/复制目标不存在返回 `ErrFolderNotFound`；`MoveMessage` 改变目标 UID 并给新 MessageID，源邮件删除；`CopyMessage` 新 MessageID/新 UID、同一 content；`DeleteMessage` 硬删；`Expunge` 按上述规则删并逐个发 `MailRemoved`（带原 FolderID/UID/MessageID）。`MessageByID`/`MessageByUID` 返回邮件 content（初始生成用 `messagegen.Generate` 小对象，不读全文）。`obs` 非 nil 时更新 `SetUsers`、`AddMessages(kind, delta)`。

- [ ] **Step 1: 写测试（先失败）**

`mailbox_test.go`（`package mailbox` 可访问内部字段）：
- `TestUserCreateNormalizedAndStandardFolders`：`GetOrCreate(" Alice@Example.COM ")` 规范化；5 个标准文件夹；同一邮箱再次 GetOrCreate 返回同一指针；`obs` 不 panic（可传 nil）。
- `TestInitialMailSparseAndDeterministic`：config bucket 固定 5 封 / size 100..200；创建用户后 INBOX count=5，未分配追加切片/override（断言内部 `len(appended)==0 && len(overrides)==0`）；两次相同 email 的新 Store 生成相同 UID 1..5、相同 size/date/envelope；日期单调且在 730 天内；`Iterate` 收集 5 条。
- `TestFlagsSparseOverrideAndVersion`：对 UID 3 `SetFlags(...,FlagSeen)` 成功、Version 增加、只产生 1 个 override；Journal 最后一条 `MailUpdated`；不存在的 UID 返回 `ErrNotFound`。
- `TestFolderCRUDAndCrossMapping`：创建 `Projects/2026` 父子（父不存在报错、重名报错）、重命名、删除空自定义成功；非空自定义删除返回 `ErrFolderNotEmpty`；标准文件夹重命名/删除返回 `ErrStandardFolder`。
- `TestAppendMoveCopyExpunge`：`Append` 分配 UIDNext/MessageID 并 Journal `MailAdded`；`CopyMessage` 到其他文件夹新 UID、同 content、源仍在；`MoveMessage` 源删除目标新 UID、Journal `MailMoved` 带 OldFolderID/OldUID；`Expunge` 只删 FlagDeleted 指定 UID 集合并按升序返回；`DeleteMessage` 后 `MessageByID` 返回 `ErrNotFound`。
- `TestExpungeRenumbersUIDs`：初始 5 封，删 UID 2 与 4 后剩余 UID 为 1,3,5（UID 数字不变），顺序/序号读取由调用方按序数映射；再用 `Append` 得 UIDNext 递增不复用。
- `TestUIDNextNeverReused`：Append 得 6，Expunge 后 Append 得 7。
- `TestInitialMailboxSparseStorage`：bucket 20000，创建用户后内部 `len(appended)==0 && len(overrides)==0`，不存在长度 20000 的元数据切片（稀疏存量语义）；`Iterate` 与 `MessageByUID` 仍可用。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/core/mailbox`；Expected: FAIL。

- [ ] **Step 3: 实现并提交**

实现上述方法；内部 `folderState` 保存 `initialCount`、`overrides map[uint32]override`、`appended []appendedMessage`、`nextUID`、`uidValidity`；`MessageID` 编码/分配保证用户内唯一；`Journal` 随用户创建。Run: `go test ./internal/core/mailbox -race && go vet ./internal/core/mailbox`；Expected: PASS。`git add internal/core/mailbox && git commit -m "Add protocol-neutral in-memory mailbox core"`。

---

### Task 7: 统一身份认证、OAuth 令牌与 NTLMv2 校验

**Files:**
- Create: `internal/core/identity/identity.go`, `tokens.go`, `ntlm.go`, `identity_test.go`

**Interfaces:**
```go
type Identity struct { Email string }
var ErrInvalidCredentials, ErrInvalidToken, ErrUnsupportedGrant error
type Service struct { /* unexported */ }
func NewService(cfg *config.Store, now func() time.Time) *Service
func NormalizeEmail(email string) string
func (s *Service) CheckPassword(password string) bool // auth.password 为空: true；否则常量时间比较
func (s *Service) AuthenticatePassword(username, password string) (Identity, error)
func (s *Service) AuthenticateToken(token, usernameHint string) (Identity, error) // usernameHint 非空时必须匹配（忽略大小写，规范化后比较）
type TokenRequest struct { GrantType, ClientID, ClientSecret, Username, Password, RefreshToken string }
type TokenResponse struct { AccessToken, RefreshToken, TokenType string; ExpiresIn int }
func (s *Service) Token(req TokenRequest) (TokenResponse, error)
type NTLMState struct { /* unexported */ }
func (s *Service) StartNTLM(type1 []byte) (*NTLMState, []byte, error)
func (s *Service) FinishNTLM(state *NTLMState, type3 []byte) (Identity, error)
```
- 共用密码：`auth.password == ""` 时任意密码通过；非空时所有用户共用；密码校验常量时间。用户名为邮箱地址（可去空白小写）；无效空用户返回 `ErrInvalidCredentials`。
- 静态 Bearer token 来自 `cfg.Current().Auth.BearerTokens`（每次读取当前配置以支持热加载）；OAuth 仅在 `auth.oauth.enabled` 时有效：`grant_type=client_credentials` 校验 client_id/client_secret 映射到配置 user；`grant_type=password` 用 username/password 校验共用密码规则；`grant_type=refresh_token` 校验已签发刷新令牌；访问令牌随机不透明值（crypto/rand 32 字节 base64url），TTL 为 `token_ttl`，带过期时间；密码 grant 返回 refresh_token（随机 32 字节），client_credentials 可不返回；过期/未知令牌返回 `ErrInvalidToken`。
- NTLMv2：解析 Type1/Type3 NTLMSSP 消息；`StartNTLM` 生成 Type2 Challenge（8 字节随机 challenge、target info、flags），保存状态；`FinishNTLM` 提取 username/domain/NTResponse/NTProof；用户名无 `@` 时用 `domain` 拼 `user@domain`，domain 为空则 `user@localhost`，规范化小写；密码非空时按 NTLMv2 公式用 MD4(UTF-16LE(password)) 验证 HMAC-MD5(NTProof over challenge+blob)，不匹配返回 `ErrInvalidCredentials`；密码为空时接受任意结构合法的 Type3 并提取身份；拒绝 NTLMv1/类型非法。无效消息返回 error。

- [ ] **Step 1: 写测试（先失败）**

`identity_test.go`：
- `TestPasswordSharedAndEmpty`：password="secret" 时 `AuthenticatePassword("a@b.com","secret")` 成功返回 `a@b.com`、错密码 `ErrInvalidCredentials`；password="" 时任意密码成功；`CheckPassword` 常量时间结果正确。
- `TestStaticBearerAndHintMismatch`：配置 `mock-token-alice -> alice@example.com`；token 单独认证成功；hint `ALICE@example.com` 成功；hint `bob@example.com` 返回 `ErrInvalidToken`/失败；未知 token 失败。
- `TestOAuthClientCredentialsPasswordRefresh`：client_credentials 正确/错误 secret；password grant 成功返回 access+refresh 且 TTL `expires_in == int(ttl/time.Second)`；refresh_token 换新 access；未知 refresh 失败；token 过期用注入时钟推进（创建 service 时传可变 now 函数）后 `AuthenticateToken` 失败；client_id 重复在配置校验已覆盖。
- `TestNTLMv2Verify`：测试辅助函数构造 Type1/Type3（用已知 password/challenge/domain/user），`StartNTLM` 返回 Type2 并能被 `FinishNTLM` 验证为 `alice@example.com`；错密码失败；password="" 时任意 well-formed Type3 提取 `alice@example.com`；篡改签名失败；NTLMv1 头失败。
- `TestNormalizeEmail`。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/core/identity`；Expected: FAIL。

- [ ] **Step 3: 实现并提交**

实现时所有配置字段都从 `cfg.Current()` 实时读取（支持热加载）；令牌与 refresh 映射用 mutex 保护；过期清理在查询时进行。Run: `go test ./internal/core/identity && go vet ./internal/core/identity`；Expected: PASS。`git add internal/core/identity && git commit -m "Add unified authentication, OAuth tokens and NTLMv2"`。

---

### Task 8: 新邮件调度器（速率公式、突发、活跃用户）

**Files:**
- Create: `internal/core/scheduler/scheduler.go`, `scheduler_test.go`

**Interfaces:**
```go
type Scheduler struct { /* unexported */ }
func New(store *mailbox.Store, cfg *config.Store, clock func() time.Time, rng *rand.Rand, obs *metrics.Registry) *Scheduler
func (s *Scheduler) Acquire(email string) func() // 登录成功调用，返回幂等 release；同一用户多连接按活跃去重
func (s *Scheduler) EffectiveRate(domain string) float64 // rate * active / max(active, min_virtual_users)；无活跃/rate<=0 返回 0
func (s *Scheduler) Run(ctx context.Context)
func (s *Scheduler) Tick(now time.Time) // 测试可直接驱动：为每个域名在到期时产生邮件并重新安排下一 tick（内部 clock 也可推进）
```
- 域名 active = 该域名当前活跃的唯一邮箱数；`Acquire` 首个连接加入、release 最后一个连接移除；`Run` 按 `EffectiveRate` 用指数间隔产生 tick，直到 ctx 取消；每个 tick 选该域名某个活跃用户，按 `Profile.NewMail` 大小范围调用 `user.AddGeneratedInbox(size, now)` 并 `obs.IncGenerated(domain)`；每 tick 以 `burst_probability` 判定突发则连续产生 2..10 封（每封重新均匀选活跃用户），否则 1 封；无用户/rate<=0 不安排发送。活跃变化或配置热加载在下一次评估时生效。

- [ ] **Step 1: 写测试（先失败）**

`scheduler_test.go`（`package scheduler` 可访问内部）：
- `TestEffectiveRateFormula`：min_virtual_users=100，1 个活跃 rate=2 => 0.02；200 活跃 => 2.0；0 活跃 => 0；rate=0 => 0。
- `TestAcquireReleaseDedup`：同一用户 acquire 两次，active=1；第一个 release 后仍 active=1；第二个 release 后 active=0；release 幂等不 panic。
- `TestTickAddsGeneratedMail`：1 活跃用户 rate=10/min_virtual_users=1，bucket initial=0；使用确定性 rng/clock 驱动 `Tick`/内部调度，断言 INBOX 收到邮件且 Journal `MailAdded`、`obs` 计数（可 nil）、大小在 `new_mail` 范围内、日期为 now。
- `TestBurstProduces2To10`：burst_probability=1，固定 rng，驱动一次 tick 断言产生 2..10 封且每封 UID 递增。
- `TestNoActiveNoMail`：无活跃时推进时间不产生邮件。
- `TestRunStopsOnCancel`：小间隔下 Run(ctx) 取消后返回不泄漏 goroutine（可选择用 sync.WaitGroup 辅助）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/core/scheduler`；Expected: FAIL。

- [ ] **Step 3: 实现并提交**

Run: `go test ./internal/core/scheduler -race && go vet ./internal/core/scheduler`；Expected: PASS。`git add internal/core/scheduler && git commit -m "Add new-mail scheduler with rate formula and bursts"`。

---

### Task 9: 故障注入层（连接包装、挂起、限速写出、协议无关原语）

**Files:**
- Create: `internal/fault/fault.go`, `conn.go`, `body.go`, `listener.go`, `fault_test.go`

**Interfaces:**
```go
type CommandFault int
const (FaultNone CommandFault = iota; FaultCommandError; FaultConnection)
type Conn struct { /* embeds net.Conn */ }
func NewConn(conn net.Conn, protocol string, defaultProfile func() config.Profile, obs *metrics.Registry) *Conn
func (c *Conn) SetProfileGetter(get func() config.Profile)
func (c *Conn) CheckConnectReject() bool // 每连接首次调用掷 connect.reject_rate；命中返回 true 并计台账
func (c *Conn) DelayConnectGreeting(ctx context.Context) // 每连接首次调用，按当前 profile 延迟 connect.slow_greeting
func (c *Conn) BeforeCommand(ctx context.Context) CommandFault // 先延迟 command.delay，再掷 network reset/close，最后掷 command.error_rate；连接故障时已关闭连接
func (c *Conn) NewBodyWriter(ctx context.Context, dst io.Writer) io.Writer
func (c *Conn) OnClose(fn func()) // 关闭时执行一次，用于 scheduler release 等
func (c *Conn) Close() error // 幂等关闭，触发 OnClose
func ResetConn(conn net.Conn) // 解包 *Conn，对 TCP SetLinger(0) 后 Close
func Hit(p float64) bool
func RandInt(min, max int) int
func Sleep(ctx context.Context, minMs, maxMs int) bool // 被 ctx 取消返回 false
type Listener struct { /* embeds net.Listener */ }
func NewListener(ln net.Listener, protocol string, defaultProfile func() config.Profile, obs *metrics.Registry) net.Listener
func WithConn(ctx context.Context, c *Conn) context.Context
func ConnFromContext(ctx context.Context) *Conn
```
- `Listener.Accept` 循环：accept 后若 `Hit(defaultProfile().PreAuthConnect.RejectRate)` 则 `ResetConn`/关闭并不返回连接（计 `pre_auth_reject`）；否则返回 `NewConn(...)`。`Conn.Read/Write` 在每次调用前按当前 profile 的 `read_hang`/`write_hang` 延迟（可被 ctx/Close 取消）；`Write` 首次调用前按 `pre_auth_connect.slow_greeting` 延迟一次（确保拒绝时 0 字节，慢问候在首字节前）。`BeforeCommand` 对 reset 优先于 close；命中时 `ResetConn` 或发/不发协议字节由调用方处理（fault 层只关闭连接并计台账，返回 `FaultConnection`）；顺序：sleep command delay → roll reset → roll close → roll error_rate（error 时计 `command_error` 返回 `FaultCommandError`）。`NewBodyWriter` 读取创建时当前 profile：`bytes_per_sec<=0` 时整段一次写出；否则按 `chunk_min/max_bytes` 随机分段、每段前按 `bytes_per_sec` sleep、并掷 network reset/close（命中则关闭底层并返回 error；reset 优先）；写操作经过 `Conn.Write` 自动应用 write_hang。所有延迟响应 context/Close 取消。
- 指标：pre_auth_reject/connect_reject/reset/close/command_error 记入 `obs.IncFault(protocol, kind)`。

- [ ] **Step 1: 写测试（先失败）**

`fault_test.go` 使用真实 loopback TCP listener：
- `TestListenerPreAuthRejectNoBytes`：defaultProfile `PreAuthConnect.RejectRate=1`；client 连接并读，期望立即 EOF 且读取字节数 0；accept 循环不会返回被拒连接；metrics 记录 fault。`RejectRate=0` 时返回可读写连接。
- `TestConnSlowGreetingBeforeFirstWrite`：`SlowGreetingMinMs=SlowGreetingMaxMs=60`；服务端 `Write("hi")`；client 测量从连接成功到收到首字节耗时 >= 50ms（留余量，避免 flaky）。
- `TestConnReadWriteHangCanceledByClose`：读挂起 200ms，client 50ms 后关连接；server Read 快速返回错误且不会等到 200ms 过去太久（断言 < 150ms）；进程不泄漏。
- `TestBeforeCommandFaultMatrix`：table 对 reset/close/error_rate 0/1 组合断言返回值（reset/close 同时 1 时连接被 reset 且 FaultConnection；error_rate=1 返回 FaultCommandError；全 0 返回 FaultNone）；metrics 对应增加。
- `TestBodyWriterZeroRateSingleWrite`：bytes_per_sec=0 用记录写入次数的 writer，断言 Write 调用 1 次且内容完整。
- `TestBodyWriterRateAndChunks`：bytes_per_sec=10000、body=5000 bytes、chunk 100..200，断言耗时 >= 0.4s（留余量 >= 0.35s）且多次 Write；重置/关闭概率 1 时返回 error 且闭合连接。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/fault`；Expected: FAIL。

- [ ] **Step 3: 实现并提交**

注意包装 `tls.Conn` 与 `*fault.Conn` 解包（`ResetConn` 递归找 `*fault.Conn` 下 TCPConn）；`Close` 关闭内部 done channel 唤醒所有 hang sleep。Run: `go test ./internal/fault -race`；Expected: PASS。`git add internal/fault && git commit -m "Add fault injection connection layer and body limiter"`。

---

### Task 10: IMAP 适配器基础（本地 go-imap fork、认证、目录/选择/状态/文件夹/追加/写操作）

**Files:**
- Create: `third_party/go-imap/`（复制模块缓存 `github.com/emersion/go-imap/v2@v2.0.0-beta.8` 全量源码、LICENSE、go.mod；删除其测试缓存产物不需要；`PATCHES.md` 记录补丁）、`internal/protocol/imap/server.go`, `session.go`, `auth.go`, `mailbox.go`, `commands.go`, `session_test.go`
- Modify: `go.mod`（加 `replace github.com/emersion/go-imap/v2 => ./third_party/go-imap`）

**Interfaces:**
- `third_party/go-imap/imapserver` 补丁：
  - `session.go` 增加 `type SessionID interface { Session; ID(idData *imap.IDData) (*imap.IDData, error) }`。
  - 新增 `imapserver/id.go`：`func (c *Conn) handleID(dec *imapwire.Decoder) error`，解析 `ID NIL` 或 `ID (key value ...)` 成 `*imap.IDData`（可复用/移植 imapclient 的 key 映射逻辑），调用 `SessionID.ID`，写 untagged `* ID (...)` 响应（nil 数据写 `* ID NIL`），返回 nil；错误用 `imap.Error` BAD。`conn.go` 的 `readCommand` switch 增加 `case "ID": err = c.handleID(dec)`；`capability.go` 在 `availableCaps` 中对实现了 `SessionID` 的会话开放 `imap.CapID`（加到 authenticated caps；或直接加入 `addAvailableCaps` 列表并校验实现，保证未实现时不广告）。`server.go` newConn 检查若广告 CapID 则 session 必须实现 SessionID（panic 类似现有）。
- `internal/protocol/imap`:
```go
type Server struct { /* unexported */ }
func New(cfg *config.Store, ms *mailbox.Store, id *identity.Service, sched *scheduler.Scheduler, obs *metrics.Registry, logger *slog.Logger) (*Server, error)
func (s *Server) Serve(ln net.Listener) error // 调用 imapserver.Server.Serve；Close 关闭
func (s *Server) Close() error
```
- Session 实现 `imapserver.Session` + `SessionNamespace` + `SessionMove` + `SessionSASL` + `SessionID`：
  - `Server.New` 创建 `imapserver.Server`：`Caps` 包含 `IMAP4rev1`、`STARTTLS`（仅当 TLS 配置可用且 `starttls=true`）、`NAMESPACE`、`MOVE`、`UIDPLUS`、`IDLE`、`UNSELECT`、`SPECIAL-USE`、`ID`；`Options.TLSConfig` 由 `tlsutil.Setup(cfg.Current().Protocols.IMAP.TLS, hosts)` 得到（mode off 为 nil）；`InsecureAuth=true`；`NewSession` 中把 `conn.NetConn()` 断言为 `*fault.Conn`（测试未经过 fault listener 时允许 nil）并保存；返回 `*Session`。`New` 如配置 TLS files 无效返回 error（启动退出码 2 由 Task16 处理）。
  - 认证：`Login(username,password)` 调 `identity.AuthenticatePassword`，成功设置 `s.user = ms.GetOrCreate(email)`、`sched.Acquire(email)`（release 存 `fc.OnClose` 或 Session.Close）、`fc.SetProfileGetter(func() config.Profile { return s.user.Profile() })`（认证前用默认 profile）；认证成功前调用 `fc.CheckConnectReject()`：命中时写 `* BYE injected\r\n` 并关闭（返回错误）；未命中则 `fc.DelayConnectGreeting(ctx)` 后返回 nil。`AuthenticateMechanisms()` 返回 `["PLAIN","XOAUTH2"]`；`Authenticate(mech)` 返回 `sasl.Server`：PLAIN 解析 identity/username/password 后走 `AuthenticatePassword` 并在成功前做 connect reject/slow greeting；XOAUTH2 解析 `user=<u>\x01auth=Bearer <token>\x01\x01` 调 `AuthenticateToken(token,user)` 同样做连接故障；机制不支持返回 error。`SessionSASL` 实现后 PLAIN 由我们处理，`LOGIN` 仍走 `Login`。
  - 命令基本语义（按 spec 4.1）：`Select`/`Examine` 只允许标准/自定义文件夹且按 IMAP 名称/路径解析（INBOX 大小写不敏感、自定义路径用 `/` 分割、支持父子；标准文件夹映射 `INBOX/Sent/Drafts/Junk/Trash`，同时 SPECIAL-USE attrs 返回）；维护 selected folder、只读标志、快照 `snapshotUIDS []uint32`（后续高级命令使用）；`Create`/`Delete`/`Rename` 映射到 mailbox 文件夹（删除/重命名只自定义；非空删除返回 `NO`）；`Subscribe`/`Unsubscribe` 记录每用户每连接订阅集合（内存态），`List`/`LSub` 返回标准+自定义邮箱、分隔符 `/`、SPECIAL-USE attrs、支持 `ref`/通配符 `*` `%`；`Status` 返回请求的 MESSAGES/UIDNEXT/UIDVALIDITY/UNSEEN/DELETED/SIZE/RECENT；`Append` 读全 literal 到内存（大小上限 64MB 返回 NO [TOOBIG]）用 `messagegen.ParseRaw` 构造 content 调 `user.Append` 返回 `APPENDUID`；`Store` 解析 flags action replace/add/remove 并调 `user.SetFlags`，非 `.SILENT` 写 FETCH flags 响应；`Copy`/`Move` 映射目标名，目标不存在返回 `NO [TRYCREATE]`，成功写 `COPYUID` 或 `MoveWriter.WriteCopyData` 并写 expunge（Move 实现 `SessionMove`，对选中文件夹逐封移动并用 `MoveWriter.WriteExpunge` 更新序号）；`Expunge` 调 `user.Expunge` 并给每封写当前序号（注意删除后序号重排：按删除前快照计算原始序号并递减偏移）；`Unselect`/`Close` 关闭选中；`Namespace` 返回 personal `("", '/')`；`ID` 记录客户端 ID 并返回 `&imap.IDData{Name:"mail-chaos", Version:"dev"}`；`Poll`/`Idle` 在 Task 11 完善（本 task 先实现基于 Journal 的 `Poll` 推送新增 EXISTS 和删除 EXPUNGE、`Idle` 循环等待/推送直到 stop，可满足基础测试）。
  - 每条认证后的会话方法调用 `s.gate(ctx)`：`s.fc.BeforeCommand`；`FaultCommandError` → `&imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeUnavailable, Text:"injected command error"}`（若 `ResponseCodeUnavailable` 常量不存在则用 `imap.ResponseCode("UNAVAILABLE")`）；`FaultConnection` → 返回 `imap.Error`/连接错误；指标 `obs.IncCommand("imap","ok"/"error"/"injected_error")`。`LOGIN`/`AUTHENTICATE` 不走 `BeforeCommand`；`NOOP`/`LOGOUT`/`CHECK` 由库处理无法 gate（文档说明与测试按此行为）。

- [ ] **Step 1: 写 IMAP 端到端测试（先失败）**

`session_test.go` 使用 `net.Listen("tcp","127.0.0.1:0")` + 临时 config Store + 真实 `go-imap/v2/imapclient`（若客户端 TLS 测试需要可加）：
- 搭建辅助 `startTestServer(t)` 返回 listener 地址、mailbox store、cfg path；配置固定 `initial_mail` 5 封、size 1024..2048、`new_mail.rate=0`，`tls.mode=off`。
- `TestIMAPLoginListSelectStatus`：客户端 `Login("alice@example.com","secret")`；`List("", "*", nil)` 含 INBOX/Sent/Drafts/Junk/Trash 且 SPECIAL-USE 属性；`Select("INBOX")` NumMessages=5 UIDNext=6；`Status` MESSAGES/UNSEEN/UIDNEXT/UIDVALIDITY 正确；`EXAMINE` 返回 ReadOnly? 库 SelectData 有 ReadOnly? 断言 EXAMINE 成功。
- `TestIMAPFolderCRUDAndAppend`：CREATE `Projects`、`Projects/2026`、LIST 可见；APPEND literal 到 `Projects` 返回 AppendData UID=1；RENAME/Delete 空文件夹成功；DELETE 非空返回 NO。
- `TestIMAPStoreCopyMoveExpunge`：FETCH 初始邮件 UID/flags；STORE +FLAGS (\Seen \Flagged) 后 FETCH 验证；COPY 2 封到 `Sent` 返回 COPYUID；MOVE 1 封到 `Trash` 验证源 UID 消失、目标存在；STORE \Deleted + EXPUNGE 验证响应和剩余数。
- `TestIMAPAuthFailures`：错密码 NO；XOAUTH2 用静态 token（配置 bearer token）原始或客户端 Authenticate 成功；token 用户名不匹配失败。
- `TestIMAPID`：原始 TCP 发送 `a1 LOGIN ...`、`a2 ID ("name" "test")`，读响应含 `* ID (`。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/protocol/imap`；Expected: FAIL。

- [ ] **Step 3: 复制 fork 并打补丁**

`MOD=$(go env GOMODCACHE)/github.com/emersion/go-imap/v2@v2.0.0-beta.8 && mkdir -p third_party/go-imap && cp -a "$MOD"/. third_party/go-imap/ && chmod -R u+w third_party/go-imap`；在 `go.mod` 加 replace；按上面接口修改 `imapserver/session.go`/`conn.go`/`capability.go`/`server.go`，新增 `imapserver/id.go`；写 `PATCHES.md` 说明来源版本、改动文件、升级步骤。验证 `go test ./internal/protocol/imap -run TestIMAPID`。

- [ ] **Step 4: 实现 Session 基础命令并跑测试**

Run: `go test ./internal/protocol/imap -v && go vet ./internal/protocol/imap`；Expected: PASS。`git add go.mod go.sum third_party/go-imap internal/protocol/imap && git commit -m "Add patched go-imap and IMAP session basics"`。

---

### Task 11: IMAP SEARCH/FETCH/IDLE 流式输出与故障接入

**Files:**
- Modify: `internal/protocol/imap/session.go`, `commands.go`, `mailbox.go`
- Create: `internal/protocol/imap/fetch.go`, `search.go`, `idle.go`, `fetch_test.go`, `raw_test.go`

**Interfaces:**
- `Session` 完整实现 Task 10 中留给本任务的 `Search`、`Fetch`、`Idle` 以及 `Poll` 的更新推送；`Fetch` 响应正文通过 `fc.NewBodyWriter(ctx, w)` 写出（section 写出包一层 body writer；header flags/envelope 等 metadata 不属于 body_transfer）。
- `Search` 支持 spec 4.1 全部 `SearchCriteria`：ALL、SeqSet/UIDSet、flags/NotFlag（Seen/Answered/Flagged/Draft/Deleted）、日期 SINCE/BEFORE/ON 与 SENTSINCE/SENTBEFORE/SENTON、Header 字段（大小写不敏感字段名；仅生成邮件的常见头 Date/From/To/Subject/Message-ID）、Size Larger/Smaller、NOT/OR；TEXT/BODY 用消息生成器流式扫描（不整封读入）。匹配序号集合或 UID 集合写入 `SearchData`。`Fetch` 支持 `FetchOptions` 请求项：Flags、InternalDate、RFC822Size、Envelope（转 `imap.Envelope`）、BodyStructure（由 `messagegen.Structure()` 转 `imap.BodyStructure`，multipart 递归）、BodySection（sections：空/HEADER/HEADER.FIELDS/HEADER.FIELDS.NOT/TEXT/MIME/数字路径.PART/TEXT/HEADER 等，带 Partial）、RFC822/RFC822.HEADER/RFC822.TEXT、UID；`BODY.PEEK` 同 section 但不设置 `\Seen`，普通 BODY/FETCH 正文后更新 Seen；`UID` 前缀由库传入 numKind 处理。
- `Idle`：用 `Journal.Subscribe` 等待事件；新邮件/移动/删除映射为 `UpdateWriter.WriteNumMessages`/`WriteExpunge`（需按当前 `snapshotUIDS` 转换序号）；直到 stop 关闭或连接断开；事件 channel 关闭时返回。`Poll` 返回待处理更新（ack 机制按库要求，可从 Journal 增量读取并更新 snapshot；如果实现简单可直接从 snapshot 差异计算）。
- 所有认证后命令经过 `gate`；body writer 故障返回连接错误中止 fetch。

- [ ] **Step 1: 写测试（先失败）**

`fetch_test.go` / `raw_test.go`（继续使用 Task10 helper，另加 TLS/原始脚本辅助）：
- `TestIMAPFetchSectionsAndPeek`：客户端 Fetch Envelope/BodyStructure/Flags/InternalDate/RFC822Size/UID；Fetch `BodySection{Section:"TEXT"}` 与全封长度等于 size；`BODY.PEEK[HEADER]` 不改变 Seen，普通 `BODY[TEXT]` 后 Seen=true；Partial 0..100 与偏移 100..200 拼接等于完整 section；附件邮件 BodyStructure 结构与附件内容大小一致。
- `TestIMAPSearchCriteria`：5 封初始邮件中设置不同 flags/日期/大小；Search ALL、UID 1:2、UNSEEN、SEEN、LARGER/SMALLER、SINCE/BEFORE（用初始邮件日期范围断言）、HEADER SUBJECT 匹配部分 seed 字符串、NOT/OR 组合；结果序号/UID 集合正确。
- `TestIMAPIdlePushesNewMailAndExpunge`：客户端 Select INBOX 后进入 IDLE；后台调用 `user.AddGeneratedInbox`（或 scheduler tick）触发 `* EXISTS` 推送；再删除一封 FlagDeleted + Expunge 触发 `* EXPUNGE`（或经另一个连接 STORE+EXPUNGE）；IDLE 收到更新后客户端 DONE 正常结束。
- `TestIMAPBodyTransferLimitsAndFaults`：配置 `body_transfer.bytes_per_sec=20000` 拉取 50KB 正文（测试用 APPEND 50KB 原始邮件或初始 size 50KB），客户端耗时 >= 50KB/20KB/s*0.7 ≈ 1.75s；配置 `network.reset_rate=1` 后登录后的 LIST 命令连接被重置/关闭（client 收到错误/EOF），且 `LOGIN` 本身仍成功；`command.error_rate=1` 时 LIST 返回带 `UNAVAILABLE` 的 NO（`imap.Error` Code/Text 断言）。
- `TestIMAPRawIDAndSASLIRAndUIDPlus`：原始 TCP 脚本覆盖 `ID`、`AUTHENTICATE PLAIN` 带 initial response（SASL-IR）、XOAUTH2 成功、`UID SEARCH` 与 `UID EXPUNGE`/`COPYUID` 响应格式、非法命令 BAD；STARTTLS：配置 TLS auto + starttls true，原始客户端发 `STARTTLS` 得 OK 后 `tls.Client` 握手并 `LOGIN` 成功（测试用 InsecureSkipVerify）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/protocol/imap`；Expected: FAIL（新测试）。

- [ ] **Step 3: 实现并提交**

Run: `go test ./internal/protocol/imap -race -v && go vet ./internal/protocol/imap`；Expected: PASS。`git add internal/protocol/imap && git commit -m "Implement IMAP search, fetch, IDLE and fault-aware streaming"`。

---

### Task 12: EWS 基础：SOAP 分发、认证（Basic/NTLM/Bearer）与读操作

**Files:**
- Create: `internal/protocol/ews/server.go`, `soap.go`, `xml_types.go`, `auth.go`, `ntlm.go`, `folders.go`, `items.go`, `errors.go`, `ews_test.go`

**Interfaces:**
```go
type Server struct { /* unexported */ }
func New(cfg *config.Store, ms *mailbox.Store, id *identity.Service, sched *scheduler.Scheduler, obs *metrics.Registry, logger *slog.Logger) *Server
func (s *Server) Handler() http.Handler // 按当前 cfg.Protocols.EWS.Path 校验路径，支持 SOAP 1.1/1.2、Basic/NTLM/Bearer、所有 EWS 操作；未认证 401 + WWW-Authenticate: Basic/NTLM
```
- 请求解析：读取 body（上限 8MB，超限 413/SOAP fault），`Content-Type` 判断 SOAP1.1 `text/xml` 或 SOAP1.2 `application/soap+xml`；根据 `SOAPAction` header 或 body 内 action 分发；提取 header 中 `ExchangeImpersonation`/`RequestServerVersion`（按需忽略不支持字段），解析 response envelope 带 `ServerVersionInfo`（version 取 `cfg.Protocols.EWS.ExchangeVersion` 当前值，默认 `Exchange2016`，响应命名空间按 SOAP 1.1/1.2）。
- 认证：Basic（`Authorization: Basic base64(user:pass)` 调 `identity.AuthenticatePassword`）；Bearer（`AuthenticateToken(token,"")`）；NTLM：`Authorization: NTLM <base64 type1/type3>` 使用 `identity.StartNTLM/FinishNTLM`，Type2 challenge 以 `401 WWW-Authenticate: NTLM <b64>` 返回；成功 Type3 后在连接上下文缓存身份（按 `fault.Conn` 存 map；httptest 无 fc 时可在 server 上以 RemoteAddr/请求上下文缓存或每次握手；实现至少保证持久连接复用）。认证成功调用 `sched.Acquire(email)` 并用 `fc.OnClose(release)`（无 fc 时 release 在请求结束但测试可不测活跃）。每请求按当前 profile：`fc.BeforeCommand` 故障映射（EWS `ErrorServerBusy` 响应）；认证成功响应/请求首次通过 `CheckConnectReject` + `DelayConnectGreeting`（连接级 once；IMAP 已实现，EWS 在首次认证请求返回前）。
- 操作（本 task 读操作与基本错误）：
  - `GetFolder`：按 `FolderShape`（IdOnly/Default/AllProperties）返回 folder 字段（FolderId、DisplayName、ParentFolderId、TotalCount、UnreadCount、ChildFolderCount、WellKnownFolderName? EWS 可输出对应字段）；支持 `DistinguishedFolderId`（inbox/sentitems/drafts/junkemail/deleteditems/msgfolderroot）与 `FolderId`。
  - `FindFolder`：`Traversal=Shallow/Deep`、`Restriction=IsEqualTo FolderClass?`（至少支持浅层/深层列出用户文件夹，返回 `RootFolder`/`Folders` + `TotalItemsInView`，支持 `IndexedPageItemView`? 可返回全部小集合；测试断言包含自定义文件夹）。
  - `GetItem`：`ItemIds` + `ItemShape`（IdOnly/Default/AllProperties、`IncludeMimeContent`、BodyType Text/HTML）；返回 Message：ItemId、ParentFolderId、Subject、DateTimeReceived、DateTimeCreated、Size、Importance、IsRead、HasAttachments、From/ToRecipients/Cc/Bcc、Body (Text/HTML 按需)、MimeContent (Base64 原始 MIME，当 IncludeMimeContent)、Attachments（FileAttachment Name/ContentType/Size，支持 `GetAttachment` 单独取内容；GetItem 中不内联 base64 除非 shape 要? 返回 AttachmentId/Name/Size 即可）；支持 `ChangeKey`（由 Version 生成稳定字符串）与 ItemId 编码（base64url 包含 folder+uid? 解密映射用 mailbox MessageID；实现约定 opaque = base64url(`<folderID>:<messageID>`）可被 GetItem/Update/Move 等解析）。
  - `FindItem`：`Traversal=Shallow`、`ItemShape`、`Restriction` 子集（`IsEqualTo`/`IsGreaterThan`/`IsLessThan`/`IsGreaterThanOrEqualTo`/`IsLessThanOrEqualTo` on `DateTimeReceived`/`DateTimeCreated`、`IsRead`/`HasAttachments`、`Contains`? 至少 spec 列出的日期比较/IsRead/文件夹范围）、`SortOrder`（DateTimeReceived/DateTimeCreated/Subject？支持常见 `DateTimeReceived`/`DateTimeCreated`/`Subject` 升/降）、`IndexedPageItemView`（MaxEntriesReturned/Offset/BasePoint Beginning）、返回 `RootFolder`/`Items`/`TotalItemsInView`/`IncludesLastItemInRange`；支持 `ParentFolderIds`（DistinguishedFolderId/FolderId）范围。
  - `GetAttachment`：按 AttachmentId 解码定位邮件路径（实现 AttachmentId = base64url(`<messageID>:<attachmentID>`）），返回 FileAttachment 内容 base64（ContentType/Name）。
  - `GetPasswordExpirationDate`：返回 `PasswordExpirationDate`（now+365d RFC3339 或 EWS 日期格式；固定远端未来时间）。
- 错误：`writeSOAPFault(w, code, message)`（SOAP 1.1 FaultCode/Detail 或 SOAP 1.2 Code）与 `writeResponseMessages` 内逐项 `ResponseClass="Error"` + `ResponseCode` + `MessageText`；至少 `ErrorItemNotFound`/`ErrorFolderNotFound`/`ErrorAccessDenied`/`ErrorInvalidSubscription`/`ErrorInvalidSyncStateData`/`ErrorServerBusy`，并映射 HTTP 状态（SOAP fault 500/400；unauth 401；其余 200 SOAP response 内带 error ResponseClass 按 EWS 惯例）。`ErrorServerBusy` 注入对应 `command.error_rate=1` 的响应（ResponseCode=ErrorServerBusy，MessageText 含 injected）。

- [ ] **Step 1: 写测试（先失败）**

`ews_test.go` 用 `httptest.NewServer(srv.Handler())`（配置文件 tls off，但 Handler 直接支持 HTTP payload；需要 fault 测试时用 fault listener+httptest.NewUnstartedServer 或 Task17）：
- 构造 SOAP 1.1 与 SOAP 1.2 请求 helper（指定 action、header、body）；`TestEWSGetFolderAndFindFolder`：Basic 认证，GetFolder inbox 返回计数/displayName；自定义文件夹（先经 mailbox store 建）FindFolder 返回；不存在文件夹返回 `ErrorFolderNotFound` item error。
- `TestEWSGetItemShapesAndMime`：GetItem 初始邮件默认 shape 返回 Subject/Size/IsRead 等；IncludeMimeContent + BodyType HTML/Text 返回 MIME 与正文；附件邮件返回 Attachment 元数据；GetAttachment 取附件字节与生成器附件一致；ItemId opaque 可重复 GetItem。
- `TestEWSFindItemRestrictionSortPaginate`：5 封初始邮件；IsRead 过滤（先 SetFlags 一封）、日期比较范围、`MaxEntriesReturned=2 Offset=0/2` 分页、`SortOrder` 降序日期；`TotalItemsInView`/`IncludesLastItemInRange` 与结果一致；非法 ItemId 返回 `ErrorItemNotFound`（ResponseClass Error 而非 SOAP fault）。
- `TestEWSAuthBasicBearerNTLM`：Basic 正确/错密码 401；Bearer 静态 token 成功；NTLM 原始 Type1/Type3 手势返回 401 challenge 然后成功（测试辅助构造 Type1/Type3 或使用 identity 的测试 helper；需两次 HTTP 请求带 Authorization NTLM，注意 HTTP 无状态可每次握手也可复用；断言最终 200 + ServerVersionInfo）。
- `TestEWSSOAPVersionsAndErrors`：SOAP1.1/1.2 响应 Content-Type 与 envelope 命名空间；未知 action SOAP Fault；路径错误 404。
- `TestEWSCommandErrorInjected`：profile command.error_rate=1 时（在 service 里需要 fault.Conn；可用 raw server 或构造带 fault.Conn 的请求上下文；若 httptest 无 Conn 则先跳过，Task17 补集成）注入请求返回 `ResponseCode=ErrorServerBusy`；本任务至少用 `fault` 包装连接的真实 listener 测试一次。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/protocol/ews`；Expected: FAIL。

- [ ] **Step 3: 实现并提交**

XML 用 `encoding/xml` 结构体 + 通用 `soapEnvelope`、动态 Body 用 `xml.RawMessage`；所有响应字段按标准 EWS 命名空间 `http://schemas.microsoft.com/exchange/services/2006/types` 和 `.../messages`；时间格式 RFC3339（UTC）。Run: `go test ./internal/protocol/ews -race && go vet ./internal/protocol/ews`；Expected: PASS。`git add internal/protocol/ews && git commit -m "Add EWS SOAP server, auth and read operations"`。

---

### Task 13: EWS 写操作、同步游标与 GetEvents 流式订阅

**Files:**
- Modify: `internal/protocol/ews/*`（新增或扩展 `sync.go`, `subscriptions.go`, `write.go`, `stream.go`, `ews_sync_test.go`）

**Interfaces:**
- `SyncFolderHierarchy`：请求 `FolderIds` + `SyncState`（可空）→ 返回 `Changes`（Create/Update/Delete Folder 项）与新的 `SyncState`（base64url 编码 journal seq + 必要信息）；首次无状态返回当前全部文件夹 Create；后续返回 seq 之后的文件夹事件；无效/过期 SyncState 返回 `ErrorInvalidSyncStateData`。
- `SyncFolderItems`：请求 `FolderId` + `SyncState`（可空）+ `MaxChangesReturned` + `ItemShape`；返回 `Changes`（Create/Update/Delete Item 项，带 ItemId/ChangeKey 或 Delete ItemId）、`SyncState`、`IncludesLastItemInRange`；首次无状态返回该文件夹当前全部邮件 Create；后续按 Journal `MailAdded`/`MailUpdated`/`MailRemoved`/`MailMoved` 过滤到该文件夹，删除/移动出文件夹输出 Delete，移动入/新增输出 Create，更新输出 Update（按 Version 去重）；`MaxChangesReturned` 分页需保证同步状态不丢项（返回当前已处理到的 seq）；过期 SyncState 返回 `ErrorInvalidSyncStateData`。
- 写操作：`CreateItem`（Message/PostItem? 至少 Message，保存 `Subject`/`Body`/`ToRecipients`/`From` 等构建原始 RFC5322 MIME 或简单 MIME，不驻留正文规则例外；放入 Drafts 默认或 `SavedItemFolderId`；返回 `ItemId`/`ChangeKey`）、`UpdateItem`（`Message` 的 `IsRead`/`Subject`/`Body`/`Categories`? 支持 IsRead、Subject，`ConflictResolution` 忽略；通过 mailbox SetFlags / 内容更新；返回 ChangeKey；`DeleteItem` 支持 `DeleteType=HardDelete`/`MoveToDeletedItems`，后者移动到 trash；`MoveItem` 修改 `ParentFolderId`；`CopyItem` 复制；`CreateFolder`/`UpdateFolder`/`DeleteFolder`）。
- 订阅流：`Subscribe`（请求 `FolderIds`、`EventTypes`、`Timeout`；生成 SubscriptionId string，存入连接/服务器 subscribes map：id→{user, journal cancel, created, expires}；返回 `SubscriptionId`、`Watermark`? 空）、`Unsubscribe`、`GetEvents`（长连接响应 `text/xml; charset=utf-8`；header flush；指定 SubscriptionId 后立即发送 `<m:GetEventsResponse>` 开头/Write 新邮件事件 `<m:NewMailEvent><t:ItemId.../><t:ParentFolderId.../></m:NewMailEvent>`，按固定 30s（可配置?）间隔心跳? 可写空? 按照 spec "固定间隔写心跳连接状态"：每 15s 写一个 `<m:StatusEvent><t:NotificationId>...`? 或 EWS 的 ConnectionStatus 心跳 `<m:ConnectionStatus>...`? 计划实现为每 15s 写 swap `<m:GetEventsResponse>` 保持连接或一条 `<m:ConnectionStatus>OK</m:ConnectionStatus>` 事件；测试用短超时缩短心跳可注入? `Server` 字段 `HeartbeatInterval time.Duration` 默认 15s 可测试覆盖）；订阅到期或请求 context 结束/连接断开时关闭并清理订阅；`GetEvents` 请求本身计入 `command.error_rate` 吗？按 spec 每条 EWS 请求执行前计数，但流式响应故障在开始时处理。
- 通知：`Journal.Subscribe` 的 `MailAdded` 事件（folder 在订阅范围且 INBOX? EventTypes NewMail 仅邮件新增）推送 NewMailEvent；`MailUpdated`/`MailRemoved`/`MailMoved` 可推相应事件（若测试需要；至少新邮件事件）。

- [ ] **Step 1: 写测试（先失败）**

`ews_sync_test.go`：
- `TestEWSSyncFolderHierarchy`：首次无 SyncState 返回 5 标准文件夹 Create；创建/重命名/删除自定义文件夹后带上次 SyncState 返回对应 Create/Update/Delete；新 SyncState 再请求返回空 Changes。
- `TestEWSSyncFolderItemsAndExpired`：首次返回 5 封 Create；修改一封 IsRead（经 mailbox SetFlags）后带 SyncState 返回 Update 且 ChangeKey 改变；Append 新邮件返回 Create；删除/移动到 Trash 后对应文件夹返回 Delete；分页 MaxChangesReturned=2 多轮无遗漏；构造过期 SyncState（先 append 触发 journal limit 小于旧 seq 或临时 SetLimit）返回 `ErrorInvalidSyncStateData`。
- `TestEWSWriteOperationsCrossCore`：CreateItem 到 Drafts 后 mailbox INBOX/Drafts 可见；UpdateItem IsRead/Subject 更新（GetItem 验证）；MoveItem 到 Trash 后源消失目标出现；CopyItem 新 ItemId；DeleteItem HardDelete 邮件消失；CreateFolder/UpdateFolder/DeleteFolder 更新 mailbox。
- `TestEWSSubscribeGetEventsNewMail`：Subscribe INBOX Timeout=1（分钟）；建立 GetEvents HTTP 请求流式读取（使用 http.Client 读取 response body，不等待结束）；后台 `user.AddGeneratedInbox` 触发事件；在超时前读到 `<NewMailEvent>` 含 ItemId/ParentFolderId；Unsubscribe 后再次新邮件不再收到（或连接结束）；连接关闭后 subscriptions 清理（检查 server 内部 map 长度）。
- `TestEWSSubscribeInvalidId`：GetEvents 未知 SubscriptionId 返回逐项 `ErrorInvalidSubscription`。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/protocol/ews`；Expected: FAIL。

- [ ] **Step 3: 实现并提交**

Run: `go test ./internal/protocol/ews -race -v && go vet ./internal/protocol/ews`；Expected: PASS。`git add internal/protocol/ews && git commit -m "Implement EWS sync, writes and streaming events"`。

---

### Task 14: Graph 基础：HTTP/OData、令牌端点、文件夹/邮件/附件读取与 batch

**Files:**
- Create: `internal/protocol/graph/server.go`, `auth.go`, `token.go`, `errors.go`, `odata.go`, `resources.go`, `folders.go`, `messages.go`, `attachments.go`, `batch.go`, `graph_test.go`

**Interfaces:**
```go
type Server struct { /* unexported */ }
func New(cfg *config.Store, ms *mailbox.Store, id *identity.Service, sched *scheduler.Scheduler, obs *metrics.Registry, logger *slog.Logger) *Server
func (s *Server) Handler() http.Handler
```
- 路径：按当前 `cfg.Current().Protocols.Graph.BasePath`（默认 `/v1.0`）匹配，支持 `/<base>/me/...` 与 `/<base>/users/{id|upn}/...`；token 端点匹配 `/<any tenant optional>/oauth2/v2.0/token`（spec 说路径匹配 `/oauth2/v2.0/token` 含租户前缀；与 base_path 无关或也在 base? 设计为任意路径后缀 `/oauth2/v2.0/token`）。路径不匹配 404 JSON OData 错误。
- 认证：除 token 端点外必须 `Authorization: Bearer <token>`，调 `identity.AuthenticateToken(token,"")`；失败 401 `{"error":{"code":"InvalidAuthenticationToken","message":"..."}}`。`/users/{id}` 若 id/upn 与 token 用户不一致返回 403 `AccessDenied`（`/me` 直接用 token 用户）。认证成功调用 `sched.Acquire` + `fc.OnClose(release)`；每请求 `fc.BeforeCommand`：`FaultCommandError` → HTTP 429 `{"error":{"code":"TooManyRequests","message":"injected command error"}}` + `Retry-After: 1`；`FaultConnection` 直接中断（不写响应/返回）；认证成功后的首次响应同样处理 `CheckConnectReject`/`DelayConnectGreeting`（若命中 reject 关闭连接）。成功请求记 `obs.IncCommand("graph","ok")`，一般错误按 error/injected_error 记账。
- 令牌端点 `POST .../oauth2/v2.0/token`：`Content-Type: application/x-www-form-urlencoded`；解析 `grant_type`, `client_id`, `client_secret`, `username`, `password`, `refresh_token` 到 `identity.TokenRequest`；成功 200 JSON `{"token_type":"Bearer","expires_in":<int>,"access_token":"...","refresh_token":"..."}`（refresh 可空时 omit/省略）；失败 401/400 标准 OAuth 错误 `{"error":"invalid_client|invalid_grant|unsupported_grant_type","error_description":"..."}`。
- OData 解析/生成：
  - `parseQuery(r.URL.Query())` 返回 `Query{Filter *FilterExpr, Select []string, Top int, Skip int, Count bool, OrderBy *OrderBy}`；`$top` 默认 10，非法/非正整数或 >1000 → 400 InvalidRequest；`$skip` 非负；`$filter` 支持 spec 4.3 所有字段/操作符（receivedDateTime/createdDateTime/sentDateTime 比较 RFC3339 时间字面量、isRead/isDraft/hasAttachments 布尔比较、subject eq/ne/contains/startswith、from/emailAddress/address eq、and/or/not/括号）；不支持字段/操作符返回 400 InvalidRequest；`$select` 参数白名单校验（支持 message/folder 字段），响应始终含 id；`$count=true` 写 `@odata.count`；`$orderby` 支持 receivedDateTime/createdDateTime/sentDateTime asc/desc（多字段逗号可支持或只单字段？spec 说支持这些字段升/降序；实现单/多字段按顺序）；`$skip` 仅在非 delta 列表允许（本任务列表路径支持；delta 任务处理 400 当与 delta 组合）。
  - 资源 DTO：`Message` 包含 spec 4.3 所有字段（id、createdDateTime、lastModifiedDateTime、receivedDateTime、sentDateTime、changed? Graph 字段; subject、bodyPreview、importance、isRead、isDraft、hasAttachments、sender、from、toRecipients、ccRecipients、bccRecipients、replyTo、internetMessageId、internetMessageHeaders、body `{contentType, content}`、uniqueBody；附件仅在 `IdOnly`? Graph 通常 messages 不内联 attachments 除非 $expand；`$expand=attachments` 可选实现? spec 未列 `$expand`；附件端点单独返回；`attachments` 字段可返回元数据数组当 `$expand=attachments`? 不强制；测试不依赖）。Folder DTO 包含 id/displayName/parentFolderId/childFolderCount/totalItemCount/unreadItemCount/wellKnownFolderName。IDs：不透明字符串编码 folderID 或 messageID（base64url(`folder:<id>`)/`message:<id>`），跨协议内部 ID 稳定（folder id 用 mailbox folder ID 编码；message id 用 MessageID 编码）；Graph 文件夹 `id` 与 `wellKnownFolderName` 映射。
  - 端点：
    - `GET /me`、`GET /users/{id}` 返回 `{"id": email, "displayName": email, "mail": email, "userPrincipalName": email}`（至少 id/mail/userPrincipalName）。
    - 文件夹：`GET /mailFolders`（顶级，支持 `$top/$skip/$filter?/$select/$count/$orderby`? 基础列表支持 select/top/skip/count/orderby displayName）、`GET /mailFolders/{id}`、`GET /mailFolders/{id}/childFolders`（或 `/mailFolders/{id}/childFolders`）、`POST /mailFolders`（body displayName + 可选 parentFolderId → 201 folder）、`PATCH /mailFolders/{id}`（displayName 重命名）、`DELETE /mailFolders/{id}`（204；非空/标准返回 400/403 OData 错误）。`GET /mailFolders` 默认包含所有顶级? Graph `mailFolders` 返回顶级文件夹；`GET /me/mailFolders` 需包含标准文件夹；测试按此。
    - 邮件：`GET /mailFolders/{id}/messages`、`GET /messages`（所有文件夹或 INBOX? Graph `/me/messages` 返回所有邮件，测试可在 INBOX 范围用 folder path；实现 `/messages` 遍历所有文件夹? 为简单及一致性：`/me/messages` 不指定 folder 时返回用户所有文件夹邮件按时间/ID 排序；`mailFolders/{id}/messages` 限定文件夹）、`GET /messages/{id}`、`GET /messages/{id}/$value`（返回原始 MIME `application/octet-stream` 或 `message/rfc822`? 按 Graph `$value` 返回 `application/octet-stream`；设 Content-Length；经 body writer 限速）、`GET /messages/{id}/attachments`（`{"value":[...]}` metadata，无 contentBytes）、`GET /messages/{id}/attachments/{aid}`（包含 contentBytes base64，经 body writer 限速？响应含附件正文算 body transfer per spec 含附件响应：整个附件 JSON 含 base64 大小；实现 body writer 包装 response writer）、`GET /messages/{id}/attachments/{aid}/$value`（附件原始字节；`Content-Type: <attachment contentType>`；经 body writer）。`GET /messages/{id}` 返回 Message DTO，若 `$select` 投影；bodyPreview 来自 `Preview()`；`body` 默认? Graph message GET default returns body? probably yes; include content text/html maybe. 附件邮件 hasAttachments=true；`internetMessageHeaders` 从 envelope from/to/date/subject 构造常见 headers 列表（name/value）。
    - 分页 `ListResponse`：`{"@odata.count": n?, "value":[...], "@odata.nextLink": "..."}` for non-delta with skip/top if more; construct absolute/relative URL by preserving query and updating `$skip` (or nextLink with current host/scheme/path+query). Graph tests can parse nextLink and follow.
    - batch：`POST /$batch`（同样支持 `/<base>/me/$batch` 或 `/<base>/$batch`? spec says `POST /$batch`；实现支持 `/<base>/$batch` 与 `/<base>/me/$batch` 和用户前缀），请求 JSON `{"requests":[{"id":"1","method":"GET","url":"/me/messages","headers":{...},"body":...}]}`；超过 20 → 400 InvalidRequest；每个子请求在内部用 `httptest.NewRecorder` 调用同一 Handler（复制外层 Authorization header 和子请求 headers；URL 若相对以 base path 开始解析；body 序列化为 JSON bytes；组装 responses 按顺序 `{"id","status","headers":{"Content-Type":...},"body":<json or text>}`）；单子请求失败不影响其他，保持顺序；返回 200。
- 所有 OData 错误统一 `{"error":{"code":"...","message":"..."}}`，状态码：400 InvalidRequest、401 InvalidAuthenticationToken、403 AccessDenied、404 ErrorItemNotFound/ErrorFolderNotFound、409? 可省；413?；controller 通过 `writeError`.

- [ ] **Step 1: 写测试（先失败）**

`graph_test.go` 用 `httptest.NewServer(srv.Handler())`（配置 bearer token `alice-token -> alice@example.com`、oauth client/password）：
- helper `doJSON(t, method, url, token, body)` 以及 `setupGraph(t)` 创建 mailbox user 5 封 + 1 封带附件? 默认 seed 需找带附件 seed 或使用 APPEND/Generate 混合邮件；通过 `user.Append(inbox, ..., messagegen.Generate(Spec{...}))` 添加一封 `multipart/mixed` 附件邮件以测附件。
- `TestGraphTokenEndpointFlows`：client_credentials 成功、错误 secret 401 `invalid_client`、password grant 成功返回 refresh_token、refresh_token 换新 access、过期（注入 clock 或 token_ttl 1ns? 可用短 TTL 配置 + 调整 fake clock 但 service 已持有 same cfg store; 在 graph test 用 `cfg` 当前 token_ttl=1ms sleep 5ms 过期 -> 401）、未知 grant 400 `unsupported_grant_type`；form content type 错误 400。
- `TestGraphMeUsersFolders`：无 token 401 `InvalidAuthenticationToken`；`GET /v1.0/me` 返回 alice；`/users/alice@example.com` 200；`/users/bob@example.com` 403 AccessDenied；`GET /v1.0/me/mailFolders` 返回 5 标准文件夹且 `wellKnownFolderName` 映射正确（inbox 的 displayName "Inbox" 等，按 spec 表）；`GET /mailFolders/{inboxID}`；`POST /mailFolders` 创建自定义、`childFolders` 可见、`PATCH` 重命名、`DELETE` 空成功/非空失败错误码；`$select=displayName` 只返回 id/displayName。
- `TestGraphMessagesListDetailValueFilters`：`GET /me/mailFolders/{inboxID}/messages` 默认 top 10 返回 5 封含所有字段 schema；`$top=2` + 跟 nextLink 翻完 5 封；`$skip=2&$top=2` 跳过 2；`$count=true` 有 `@odata.count`；`$filter=isRead eq false` 初始全未读 5 封；SetFlags 一封后 `isRead eq true` 1 封；`subject contains ...` 匹配 seed subject；时间 `receivedDateTime ge ...`；`$orderby=receivedDateTime desc` 顺序降；`$select=id,subject,isRead` 仅 3 字段+id；非法 filter 400 InvalidRequest；`$top=1001` 400；`GET /messages/{id}` 详情字段（bodyPreview、from/to、internetMessageHeaders、hasAttachments）；`GET /messages/{id}/$value` 返回 MIME 字节，长度等于 mailbox meta.Size、前缀 `Date:`；不存在 id 404 `ErrorItemNotFound`。
- `TestGraphAttachmentsAndValue`：附件邮件 `hasAttachments=true`；`GET .../attachments` 返回列表无 contentBytes，字段 id/contentType/size/name；`GET .../attachments/{aid}` 包含 base64 contentBytes 解码后长度等于附件 Size；`.../attachments/{aid}/$value` 原始字节长度等于 Size；限速 profile 下 `$value`/附件响应耗时测试（小 profile，或留 Task17）。
- `TestGraphBatch`：`POST /v1.0/me/$batch` 两个子请求（GET /me, GET /me/mailFolders）按序返回 200/响应体；含不存在子请求 404 但其他仍成功；21 个子请求 400；超过? batch body 无效 400。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/protocol/graph`；Expected: FAIL。

- [ ] **Step 3: 实现并提交**

Run: `go test ./internal/protocol/graph -race && go vet ./internal/protocol/graph`；Expected: PASS。`git add internal/protocol/graph && git commit -m "Add Graph v1.0 read API, OAuth token endpoint and batch"`。

---

### Task 15: Graph delta、写操作与跨协议状态一致

**Files:**
- Modify: `internal/protocol/graph/*`；Create `delta.go`, `write.go`, `graph_delta_test.go`

**Interfaces:**
- `GET /mailFolders/{id}/messages/delta`、`GET /messages/delta`：首次无 `$deltatoken`/`$skiptoken`：返回当前文件夹/所有邮件的初始集合（分页 `@odata.nextLink`，最后 `@odata.deltaLink` 含 base64url JSON `{"seq": <Journal.CurrentSeq()>, "folder":"<folderID 或空>"}` 的 `$deltatoken`）；带 `$deltatoken`：解析校验 `Journal.Since(seq)`；若 `ok=false` → HTTP 410 `{"error":{"code":"SyncStateNotFound",...}}`；若 ok，将 `MailAdded`/`MailUpdated`/`MailMoved`/`MailRemoved` 映射为当前文件夹范围的 item 或 `{"id":"<messageID>","@removed":{"reason":"deleted"}}`；`MailMoved` 对离开的 folder 输出 removed、对进入的 folder 如果匹配查询范围输出新 item（在 `/messages/delta` 全范围则输出新 item 或 removed? 规定：move 在源 folder delta 输出旧 id removed + 新 folder item? 简化：在指定 folder delta：源 folder 输出 old removed，目标 folder 输出 new item；全用户 delta：输出新 item，old id 不再需要或输出 removed old id? 规格说 Graph delta 使用 `@removed`；测试按我们定义断言）；支持 `$deltatoken` 与 `$top` 分页（`nextLink` 带 `$skiptoken` 续页，最终 `deltaLink` 带 `$deltatoken`）；`$skiptoken` 编码 `{seq, offset, folder}`；`$filter` 可与 delta 组合（按查询过滤变更项? Graph 对 delta filter 有限制；本实现支持对返回 item 应用 filter? 测试基本不含 filter+delta 或支持过滤当前消息）；非法/过期 token 410；delta 与 `$skip` 组合 400 InvalidRequest。
- 写操作：
  - `POST /messages` 与 `POST /mailFolders/{id}/messages`：JSON body 含 subject/body{contentType,content}/toRecipients/from/cc/bcc/isDraft 等；构造原始 RFC5322/MIME（简单文本/HTML message，UTF-8/7bit；若含附件? 可只支持无附件创建）；isDraft=true 默认放入 drafts，否则放入 drafts? Graph POST /messages 创建草稿默认 drafts；若 `POST /mailFolders/{id}/messages` 指定 folder? 按 Graph 语义创建到该 folder；返回 201 Message DTO（id/changeKey? Graph 无 ChangeKey）并 Journal MailAdded；`PATCH /messages/{id}`：支持 isRead、subject?（Graph PATCH 支持 isRead/categories 等；实现 isRead、subject 可选，更新 mailbox flags/内容? mailbox 没有内容更新方法；可只支持 isRead，subject 变更返回 400? spec 写操作 common: isRead 等属性；实现 isRead，其他不支持字段返回 400 InvalidRequest）；`DELETE /messages/{id}`：移动到 trash? Graph 语义移到 Deleted Items（trash 文件夹）；返回 204，Journal 事件；`POST /messages/{id}/move`：body `{"destinationId":"<folderID>"}` 或 `"destinationId":"deleteditems"`/well-known name? 解析 id/well-known；调用 mailbox.MoveMessage，返回 201 新 Message DTO；`PATCH/DELETE/POST /mailFolders/...` 已有读写。
- 确保 Graph 与 EWS/IMAP 对同一 mailbox 的 flags/move/delete 状态一致（通过 mailbox shared）。

- [ ] **Step 1: 写测试（先失败）**

`graph_delta_test.go`：
- `TestGraphDeltaInitialAndIncremental`：首次 `/mailFolders/{inboxIDs}/messages/delta` 返回 5 item + `@odata.deltaLink`；带该 deltaLink 无变化再次请求返回空 value + 新 deltaLink；更新一封 isRead、Append 新邮件、Move 一封到 trash、Delete 一封后 delta 返回对应 Update/Create/removed 项（检查 id/`@removed`）；分页 `$top=2` 跟 `@odata.nextLink` 到最终 deltaLink 无遗漏；`/messages/delta`（全用户）也返回变化。
- `TestGraphDeltaExpired410`：创建 journal limit 小/或 trigger >limit entries 后使用旧 delta token 请求 → 410，body error.code=`SyncStateNotFound`；格式非法 delta token → 400 InvalidRequest；`$skip` + delta token → 400。
- `TestGraphWriteOperations`：POST 创建草稿（isDraft true）出现在 Drafts 且 mailbox 可见；PATCH isRead 更新（GET 验证 isRead true，且 IMAP/EWS 读取 flag via mailbox test? 测试至少 mailbox MessageByID flags 同步）；POST /messages/{id}/move 到 trash 后源 folder 列表消失目标出现且 id 改变/旧 id 404；DELETE 移入 trash 或删除表现（按实现定义：删后消息在 trash? 若移动到 trash 则 GET folder messages 包含；写测试断言具体约定，需在计划中明确：采用 Graph 语义 DELETE 移动到 trash）；`POST /messages` 无 auth 401；无效 destinationId 404 `ErrorFolderNotFound`。
- `TestGraphWriteValidation`：POST 无 body/空 subject? 允许空 subject? 格式错 JSON 400 InvalidRequest；PATCH 不支持字段/categories 返回 400；DELETE 不存在 404 ErrorItemNotFound。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/protocol/graph`；Expected: FAIL。

- [ ] **Step 3: 实现并提交**

Run: `go test ./internal/protocol/graph -race -v && go vet ./internal/protocol/graph`；Expected: PASS。`git add internal/protocol/graph && git commit -m "Implement Graph delta, message writes and move/delete"`。

---

### Task 16: 聚合运行时、CLI 子命令、管理端口、热加载与优雅退出

**Files:**
- Create: `internal/server/server.go`, `admin.go`, `server_test.go`
- Modify: `cmd/mail-chaos/main.go`, `cmd/mail-chaos/main_test.go`
- Create: `cmd/mail-chaos/serve.go` 或在 main 中实现；`config.example.yaml`

**Interfaces:**
```go
package server
type Endpoints struct { IMAP, IMAPImplicitTLS, EWS, Graph, Admin string }
type Server struct { /* unexported */ }
func New(cfg *config.Store, logger *slog.Logger, obs *metrics.Registry) *Server
func (s *Server) Start(ctx context.Context) (Endpoints, error) // 绑定所有监听、启动协议服务/scheduler/admin/cfg.Watch；返回实际监听地址（含 :0 分配后）
func (s *Server) Shutdown(ctx context.Context) error // 优雅关闭，清理挂起连接与 scheduler
func (s *Server) Run(ctx context.Context) error // Start + 等 ctx.Done 或运行错误 + Shutdown(WithTimeout(cfg.ShutdownTimeout))
```
- `cmd/mail-chaos`：
  - 解析全局 `-log-level`、`-log-format`，子命令 `serve`（默认无参即 serve）、`validate`、`profile -user <email>`、`version`；各命令支持 `-config`（默认 `config.yaml`）。未知 flag/用法错误 -> stderr + exit 2；配置加载/校验失败 -> stderr 全部 problems + exit 2；`validate` 成功 stdout 打印配置摘要（日志级别/格式、各协议监听地址、domain 数量、TLS mode，绝不打印 password/token）exit 0；`profile -user` 用规范化邮箱域名调 `cfgStore.ProfileFor` 输出 YAML（`yaml.Marshal`）exit 0，缺 `-user`/非法邮箱 exit 2；`serve` 按配置设置 slog（text/json、level、stderr），覆盖全局 flag；启动日志打印配置路径、监听地址、TLS 指纹、关键默认摘要，不打印 secrets；收到 SIGINT/SIGTERM 取消 ctx 并 `Shutdown`；运行错误 exit 1。
  - `Run` 在测试中可注入信号? 用 `signal.NotifyContext`；测试可跑子进程或测试 `server` 包直接。为可测试性，把 `serve` 实现成 `runServe(ctx, args, stdout, stderr, signalCtx)` 或测试 `validate/profile/version` 和 `server` 包生命周期。
- Server.Start：
  - `cfg := cfgStore.Current()`；构建 metrics Registry；`mailbox.NewStore`、`identity.NewService`、`scheduler.New`；protocol servers（`imap.New`/`ews.New`/`graph.New`）；协议 `New` 的 TLS 配置使用启动时 config 快照（tlsutil.Setup；若失败返回 error -> CLI 退出 2 或 1；配置校验已检查 files；实际 Setup 失败按配置错误返回 2 更好：在 CLI/Start 返回 typed error；计划规定 `Start` 对 TLS/监听失败返回 error，CLI 若 `config.Load`/validate 已过但 `Start` 失败返回 1? 规范退出码 2 配置/用法；Setup 证书失败属于配置错误，Task 2 已校验存在/解析；监听绑定失败属运行期 1）。
  - 启动监听：IMAP `ListenAddr` 非空：`net.Listen("tcp", addr)` -> `fault.NewListener(ln,"imap", defaultProfile, obs)` -> `imap.Serve`；若 `ImplicitTLSListenAddr` 非空且 TLS 配置非 nil：`net.Listen` -> fault listener -> `tls.NewListener(..., tlsCfg)` -> `imap.Serve`；IMAP `Server.New` 的 `Options.TLSConfig` 在 `StartTLS==true && tlsCfg!=nil` 时设置，否则 nil。EWS/Graph：`ListenAddr` 非空：`net.Listen`；若 `TLS.Mode != off` 且 tlsCfg != nil 则 `tls.NewListener(faultListener, tlsCfg)` 否则用 faultListener；`http.Server{Handler: proto.Handler(), ConnContext: fault.WithConn if conn is *fault.Conn}`；`go srv.Serve(ln)` 捕获 ErrServerClosed；记录实际地址（`ln.Addr().String()` after wrapping? Save base ln.Addr before wrapping）到 Endpoints。HTTP 服务器对 EWS/Graph 分别独立；注意 Handler 动态读取 path/base_path。
  - Admin：若 `Admin.ListenAddr` 非空：独立 http.Server（不经 fault）；`/healthz` 200 `ok\n`；`/metrics` `obs.WritePrometheus`（Content-Type `text/plain; version=0.0.4`）；`/debug/config/effective?domain=x` 返回 `cfg.ProfileFor(domain)` 的 YAML，无 secrets；其他 404。
  - 启动 `sched.Run(ctx)`、`cfg.Watch(ctx)`。
  - Shutdown：取消内部 context；停止 scheduler；关闭 listeners；`http.Server.Shutdown(shutdownCtx)`（用传入 ctx 或超时由调用方提供）；`imap.Server.Close()`；`fault.Conn` 挂起连接关闭/唤醒；等待 goroutines；idempotent。
- `server_test.go`：`TestStartEndpointsAndShutdown`（配置三协议 `127.0.0.1:0` + admin `127.0.0.1:0`，Start 返回非空地址可连接；Shutdown 后连接拒绝）；`TestShutdownCancelsHangingConnections`（profile read_hang/write_hang 极大，建立 IMAP 连接并触发挂起或连接 socket 不活跃，调用 Shutdown(ctx timeout 200ms) 在 <1s 返回，不泄漏）；`TestAdminHealthMetricsDebugNoSecrets`（配置 auth.password/oauth secret；GET /healthz 200 ok；/metrics 包含指标；/debug/config/effective?domain=example.com 返回 YAML 不含 password/token 值）；`TestGracefulHotReloadListenerUnaffected`（修改 profile network.reset_rate 后已在运行连接行为变化见 Task17 或此测试仅改配置并等待 Watch 生效）。
- `main_test.go` 增加：`validate` 对非法配置退出 2 且 stderr 含多个路径；`validate` 对合法 config.example.yaml 退出 0 输出摘要且不含示例 password？示例 empty；`profile -user` 输出 YAML；`serve` 对坏配置退出 2；`serve` 收到 signal/ctx? 子进程集成可跳过，直接测试 `server`。

- [ ] **Step 1: 写测试（先失败）**

按上面测试名写 `server_test.go` 与扩展 `main_test.go`，先运行 `go test ./internal/server ./cmd/mail-chaos` 确认 FAIL。

- [ ] **Step 2: 实现 server 与 CLI**

实现 `internal/server`、`cmd/mail-chaos` 接线、`config.example.yaml`（完整示例匹配 spec 5.2 的可运行值，TLS auto 或 off? 示例用 spec 5.2 原样：auto、password 空、初始 bucket 等；`make build` 可跑）。更新 README 用法与配置摘要、spec 链接，文档说明差异/例子。

- [ ] **Step 3: 运行测试并提交**

Run: `go test ./internal/server ./cmd/mail-chaos -race -v && go vet ./...`；Expected: PASS。`git add internal/server cmd/mail-chaos config.example.yaml README.md && git commit -m "Add server runtime, CLI commands, admin port and hot reload"`。

---

### Task 17: 跨协议一致性、故障矩阵集成、性能门禁与收尾

**Files:**
- Create: `internal/server/integration_test.go`, `internal/server/fault_matrix_test.go`, `internal/core/messagegen/memory_test.go`, `internal/core/mailbox/memory_test.go`
- Modify: `README.md`（最终用法/示例/限制）, `docs/superpowers/specs/2026-12-22-email-mock-server-design.md`（仅当实现发现细节偏差时同步，不改范围）

**Interfaces:**
- 无新增公共 API；集成测试通过 `server.Server.Start`（配置 `listen_addr: 127.0.0.1:0`）获得实际地址，IMAP 用 `imapclient`，EWS/Graph 用 `net/http` + 自签 TLS client（TLS auto 时 InsecureSkipVerify），admin 用 HTTP。

- [ ] **Step 1: 写跨协议一致性集成测试（先失败）**

`TestCrossProtocolConsistency`：
1. 配置 `initial_mail` 固定 3 封/大小 1024..4096、`new_mail.rate=0`、`auth.password="secret"`、静态 bearer token `alice-token->alice@example.com`、三协议监听 `127.0.0.1:0` + TLS off（或另一个 TLS auto 测试）。启动 server 得 endpoints。
2. IMAP 登录 alice，SELECT INBOX 取 3 封 UID 1..3 及邮件 1 原始 MIME（FETCH BODY.PEEK[]），大小记录。Graph `GET /v1.0/me/mailFolders/{inbox}/messages` 得 3 封；Graph `$value` 读取同一封（按 UID/顺序映射？协议 ID 不同，使用 Subject/收到日期匹配或按序拿第 1 封）原始 MIME 与大小，断言与 IMAP 字节完全一致；EWS GetItem（IncludeMimeContent）同一封 MIME 解码与大小一致。
3. IMAP STORE \Seen + Flagged 第一封；Graph `GET /messages/{id}` 断言 `isRead=true`；EWS GetItem 断言 `IsRead=true`。
4. EWS UpdateItem IsRead=false 第二封（或第三封）；IMAP FETCH flags 反射；Graph 读取 `isRead=false`。
5. IMAP MOVE 一封到 Trash；EWS FindItem Trash 与 Graph `mailFolders/trash/messages` 均能看到，INBOX 列表 2 封。
6. Graph POST folder 创建自定义 `GraphOnly`；IMAP LIST 包含 `GraphOnly`；EWS FindFolder 包含；IMAP 重命名后在 Graph/EWS 可见；IMAP DELETE 空自定义后三协议消失。
7. 新邮件：配置 `new_mail.rate=10` 或直接 `user.AddGeneratedInbox` 后在 IMAP 连接 NOOP/IDLE、EWS Subscribe/GetEvents、Graph delta 均能观察到新邮件；跨协议比较同一新邮件大小/内容一致。
`TestTLSProtocols`：三协议 TLS auto 各自启动；IMAP implicit TLS 连接（`tls.Client`）与明文 STARTTLS 均登录成功；EWS/Graph HTTPS 请求成功；启动日志/Endpoints 无 secrets；TLS files 配置使用自签文件握手成功（可先用 tlsutil 生成临时文件再写 config）。

- [ ] **Step 2: 写故障矩阵集成测试（先失败）**

`TestFaultMatrixAcrossProtocols`：对 imap、ews、graph 各用临时 config + server.Start 在回环上分别验证：
- `pre_auth_connect.reject_rate=1`：IMAP 连接立即 EOF 0 字节；EWS/Graph HTTP 客户端连接被关闭（无响应字节）；`pre_auth_connect.slow_greeting=60..60`：IMAP 首字节延迟 >=50ms；EWS/Graph 首个 HTTP 响应延迟 >=50ms。
- `connect.reject_rate=1`：IMAP LOGIN 后连接收到 `* BYE` 或关闭；EWS/Graph 认证请求响应连接中断（client error/EOF 或非 200 后关闭? 断言无成功认证响应/连接关闭，按 fault 层行为写测试）。
- `command.error_rate=1`：IMAP `SELECT` 返回 tagged NO 含 `UNAVAILABLE`；EWS 请求返回 `ErrorServerBusy`；Graph 返回 429 `TooManyRequests` 且 `Retry-After: 1`。
- `network.reset_rate=1`：登录/认证成功后下一条命令/请求连接被重置/关闭（IMAP 用 LIST；Graph GET /me/mailFolders；EWS FindFolder），client 收到 EOF/错误，无正常响应；`network.close_rate=1` 行为正常关闭（IMAP 收到/连接关闭）；两者同 1 时 reset 优先。
- `command.delay_min/max=40`：单条命令耗时 >=30ms。
- `body_transfer.bytes_per_sec=20000`：Graph `$value` / EWS GetItem MIME / IMAP FETCH BODY 返回 50KB 正文耗时 >=1.5s（留余量）。
- 热加载：保持一个已登录 IMAP 连接，运行中把 config 文件 `network.reset_rate` 从 0 改为 1；等待 `cfg.Watch`（轮询直到 `cfg.Store.Current()` 变化或 2s 内重试）；下一条 LIST 被重置；再写坏配置不改变当前行为；把 startup-fixed `protocols.imap.listen_addr` 改掉后旧地址仍可连接且日志/行为保留旧监听。
- 该测试可能跨多个 server 实例；helper 用 `t.Cleanup` 关闭；时间阈值留足余量避免 CI flake。

- [ ] **Step 3: 写性能/内存门禁测试（先失败）**

- `messagegen/memory_test.go`:
  - `TestStreamingReadMemoryBounded`：生成 `Size=16<<20` 的邮件；`testing.Benchmark` 或 `runtime.MemStats` 在循环中用 32KB buffer 从 `ReadAt` 顺序读完并累计校验和；断言 `res.AllocedBytesPerOp() < 1<<20`（16MB 消息读完整封分配不得超过 1MB）且 allocs 很小（若 `testing.Benchmark` 不稳定，可改为在 `-bench` 中记录并在 test 用 `testing.Benchmark` 断言；若失败调整阈值到合理 O(chunk) 级别），同时读 16MB 耗时应合理。
  - `TestGeneratedReadSmallChunkAllocs`：单次 1KB chunk ReadAt 的 `testing.AllocsPerRun` <= 1（零分配/常量）。
- `mailbox/memory_test.go`:
  - `TestInitialMailboxSparseMemory`：20000 封初始邮件用户，创建后 `runtime.ReadMemStats` 前后堆增长 < 2MB（或内部结构 `len(appended)==0 && len(overrides)==0` + 不保留 20000 条元数据），`Iterate` 前 10 封可读且 `MessageByUID` 可用；`BenchmarkIterate20k` 供人工检查。

- [ ] **Step 4: 最终质量门禁与提交**

Run:
```sh
go test ./... -race
go vet ./...
go list -m all | grep -i 'ksogit\|kingsoft' && exit 1 || true
go test ./... -run 'TestCrossProtocolConsistency|TestTLSProtocols|TestFaultMatrixAcrossProtocols|TestStreamingReadMemoryBounded' -v
```
Expected: 全绿；无私有依赖；`go test ./internal/core/messagegen -run TestStreamingReadMemoryBounded` 通过；`go test ./internal/core/mailbox -run TestInitialMailboxSparseMemory` 通过。若测试失败按 systematic-debugging 修正实现而非放宽 spec。`git add -A && git commit -m "Add cross-protocol, fault-matrix and memory integration tests"`。最后更新 README（CLI 示例、协议与认证矩阵摘要、配置字段说明、限制与非目标）并检查 `git status` 干净；本地提交即可，不自动 push。

---

### Task 18: 黑盒 E2E 测试基础设施与全链路场景

**Files:**
- Create: `internal/testutil/testutil.go`（生产 package 中仅 `_test.go` 或单独测试工具包；不要被 `cmd` 引用）、`internal/testutil/fakes.go`（可选 fake clock helper）、`tests/e2e/harness_test.go`、`tests/e2e/clients_test.go`、`tests/e2e/smoke_test.go`、`tests/e2e/auth_tls_test.go`、`tests/e2e/cross_protocol_test.go`
- Modify: `Makefile`（增加 `test-e2e`、`test-e2e-race` targets）；`docs/superpowers/specs/2026-12-22-email-mock-server-test-design.md` 如实现发现需补充细节
- Test files: `//go:build e2e` 仅用于 `tests/e2e/*_test.go`

**Interfaces:**
- E2E harness（只在 `tests/e2e` 内使用）：
```go
type Proc struct { Cmd *exec.Cmd; Stdout, Stderr *bytes.Buffer; Addr Endpoints }
type Endpoints struct { IMAP, IMAPImplicitTLS, EWS, Graph, Admin string }
func BuildBinary(t testing.TB) string // 构建一次缓存，支持 MAIL_CHAOS_BIN 环境变量指向 -race 二进制
func StartProc(t testing.TB, yaml string, env ...string) *Proc // 写临时配置、启动 serve、轮询就绪、t.Cleanup 清理
func (p *Proc) Signal(t testing.TB, sig os.Signal) int // 发送信号并等待退出，返回退出码
func WaitFor(t testing.TB, timeout time.Duration, cond func() bool) // 轮询（10ms 间隔）直到 true 或 fatal
func FreePort(t testing.TB) int // 分配后关闭的空闲 TCP 端口，或配置用 127.0.0.1:0 后从 admin/日志/端点读取实际端口
```
- 独立客户端（只用标准库 + `go-imap/v2/imapclient`，不 import `internal/protocol`）：
  - IMAP: `DialIMAP(addr string) (*imapclient.Client, error)`、`DialIMAPTLS(...)`、`DialIMAPStartTLS(...)`。
  - EWS: `EWSClient{BaseURL, Username, Password, Bearer string}` 方法 `Do(ctx, bodyXML string) (status int, respBody []byte, err error)` + 独立 XML 模板（SOAP1.1/1.2）和 `NTLM` 握手 helper。
  - Graph: `GraphClient{BaseURL, Token string}` 方法 `Get/Post/Patch/Delete` 返回 status/body/headers，helpers 解析 JSON map 而不依赖服务端 DTO。
  - Admin: `AdminClient` GET `/healthz`、`/metrics`、`/debug/config/effective?domain=`。
- 测试配置构造 helper：`baseE2EConfig(t, opts)` 生成合法 YAML（三协议 + admin 监听 `127.0.0.1:0`、TLS 模式可指定、`auth.password`、静态 token、`initial_mail` 固定、`new_mail.rate=0`、`shutdown_timeout`），写临时文件。

- [ ] **Step 1: 写 harness/client 与 smoke/E2E 测试（先失败）**

实现上述 harness 和独立客户端，先写核心场景（后续 Task 19 扩展）：
- `TestE2ESmokeAllProtocols`：`StartProc` 带三协议+admin 配置（TLS off 与 TLS auto 各一个子测试）；等待 `/healthz` 200 `ok`；IMAP LOGIN、EWS Basic 请求（`GetFolder` Inbox）、Graph Bearer `/me` 与 `/mailFolders` 均成功；读取同一封初始邮件的原始 MIME（IMAP `BODY.PEEK[]`、EWS `GetItem IncludeMimeContent`、Graph `$value`）断言字节/大小一致；进程 stderr/stdout 无 `panic:`；停机后端口关闭。
- `TestE2ECLIAgreement`：用 `exec.Command(bin, ...)` 直接跑 `version`（0 且含 mail-chaos）、`validate -config bad.yaml`（退出 2，stderr 含多个字段路径）、`validate -config good.yaml`（0 且 stdout 无 password/token 值）、`profile -user alice@example.com`（0 且输出合法 YAML 含合并 Profile）、未知命令/缺 flag（2）、`serve -config bad.yaml`（2 且未监听）。
- `TestE2EAuthTLSMatrix`：子测试覆盖 IMAP 明文 LOGIN/PLAIN/XOAUTH2/STARTTLS/隐式 TLS；EWS Basic/Bearer/NTLMv2（用独立 NTLM Type1/Type3 构造 helper 生成真实握手）；Graph OAuth client_credentials/password/refresh 与静态 Bearer；错误密码/token 被拒；TLS auto 启动日志含 `sha256`/指纹但无密码/token；TLS files 用自签临时证书启动并握手成功（TLS client InsecureSkipVerify）。
- `TestE2ECrossProtocolLifecycle`：IMAP STORE \Seen → Graph GET 消息 `isRead=true`、EWS GetItem `IsRead=true`；反向 EWS UpdateItem IsRead=false → IMAP FETCH flags/Graph false；IMAP MOVE/COPY/EXPUNGE、Graph PATCH/DELETE/move、EWS MoveItem/DeleteItem 后三协议列表一致性；Graph/IMAP/EWS 创建/重命名/删除自定义文件夹互见；附件邮件经三协议读取附件字节一致。
- `TestE2ESyncAndEvents`：启动三协议，IMAP 连接 IDLE、EWS Subscribe+GetEvents 长连接（使用可取消 context/读 goroutine）、Graph 获取 deltaLink；通过另一协议 APPEND/Graph POST 创建新邮件；`WaitFor` 三路在 5s 内分别观察到 EXISTS/NewMailEvent/delta 新增项；随后取消/断开订阅，`WaitFor` server 指标/进程保持健康且无 panic；scheduler 场景用 rate=1000/min_virtual_users=1 启动并轮询 IMAP 新邮件出现（带 5s 截止，出错信息含 stderr）。
- `TestE2EHotReload`：`StartProc` 后用文件替换写新 YAML（原子 rename 或写同文件并改 mtime）：profile `network.reset_rate` 0→1，已登录 IMAP 连接下一条 `LIST` 被断开/错误；auth 追加 bearer token 后 Graph 新 token 立即可用；写非法 YAML 后旧配置行为仍正常；改 `protocols.imap.listen_addr` 后旧端口仍可连且日志出现忽略启动期字段的 warn；等待重载用 `WaitFor` 轮询行为而非固定 sleep。
- `TestE2EGracefulShutdown`：建立 IMAP IDLE 连接、一个限速大正文 Fetch、EWS GetEvents 流、Graph 限速下载；向进程发送 `SIGINT`/`SIGTERM`；断言在 `shutdown_timeout` + 余量内退出码 0，所有客户端连接在期限附近收到 EOF/错误，进程被回收；再起一次验证端口可复用。
- `TestE2EAdminAndObservability`：`/healthz`、`/metrics` 包含约定指标并在操作后计数增加、`/debug/config/effective?domain=example.com` 返回合并 Profile YAML 且不含 password/token/secret 值；日志 `format=json` 为可解析 JSON lines、`level=debug/info/warn` 过滤生效、敏感值不出现在捕获输出；启动日志含各监听地址与 TLS 指纹（auto）。
- `TestE2EConcurrentClients`：10 个并发客户端（IMAP/EWS/Graph 混合）重复读取/搜索/标记/移动，使用 `WaitFor`/sync.WaitGroup 等待成功；进程无 panic，最终 mailbox 查询状态一致；`MAIL_CHAOS_BIN` 指向 `-race` 构建时覆盖 `make test-e2e-race`。

- [ ] **Step 2: 运行 E2E 测试确认失败**

Run: `go test ./internal/testutil`（若有常规测试）和 `make test-e2e`；Expected: FAIL（初始无实现/二进制或接口缺失）。

- [ ] **Step 3: 实现 harness、独立客户端与 Makefile targets**

实现 `internal/testutil`（仅测试可用：写入/替换临时 config YAML、wait 轮询、FreePort、TLS 临时 cert、raw TCP 读取、golden 读取 helper；不引用协议包）；实现 `tests/e2e` 的编译缓存、进程管理、客户端与上述用例；Makefile 增加：
```make
test-e2e: build
	go test -tags=e2e ./tests/e2e -v -timeout 5m
test-e2e-race: build-race
	go test -tags=e2e ./tests/e2e -v -timeout 10m # MAIL_CHAOS_BIN=./mail-chaos-race
```
（`build-race` 用 `go build -race -o mail-chaos-race ./cmd/mail-chaos`，加入 `.gitignore`。）

- [ ] **Step 4: 运行 E2E 并提交**

Run: `make test-e2e`；Expected: 全部 E2E 通过（若环境网络/进程限制导致无法跑，记录原因但不得跳过 smoke/cross-protocol 核心用例）。Run: `go test ./... -race && go vet ./...`；Expected: PASS。`git add internal/testutil tests/e2e Makefile .gitignore docs/superpowers && git commit -m "Add black-box E2E test harness and scenarios"`。

---

### Task 19: 扩展故障 E2E、模糊测试、负面/资源边界与质量门禁

**Files:**
- Create: `tests/e2e/fault_matrix_test.go`, `tests/e2e/observability_edge_test.go`（或合并到已有 e2e 文件）、`internal/core/messagegen/fuzz_test.go`、`internal/protocol/graph/fuzz_test.go`、`internal/protocol/ews/fuzz_test.go`、`internal/protocol/imap/fuzz_test.go`、`internal/server/negative_test.go`、`docs/testing.md`
- Modify: `Makefile`（`test-fuzz`、`test-bench`、`coverage`、`check` targets）、`README.md`（测试说明与人工真实客户端 smoke 清单）

**Interfaces:**
- Fuzz targets：
```go
func FuzzMessagegenParseRaw(f *testing.F) // 种子: 空、最小、三变体邮件、乱码；不 panic，error 可为 nil 或错误
func FuzzGraphFilter(f *testing.F) // 种子: 合法/非法 filter 字符串；调用 Graph filter parser（或经 Handler 针对 /messages?$filter=... 返回 400/200）
func FuzzEWSSOAPAction(f *testing.F) // 种子: SOAP1.1/1.2 合法请求、截断 XML、未知 action、超深嵌套（限制）；Handler 不 panic
func FuzzIMAPCommand(f *testing.F) // 种子: 原始 IMAP 命令/字面量边界/超长行；对回环服务发送后读响应，连接关闭/错误属正常，不 panic/不泄漏 goroutine
```
- 质量门禁 Make targets（按 test design doc 第 8 节）：
```make
test-fuzz: # 每个 target fuzz 15s，失败非零退出
test-bench: # messagegen/mailbox/protocols 基准 + -benchmem
coverage: # go test ./... -coverprofile=coverage.out; go tool cover -func=coverage.out | tail...
check: test test-e2e vet 并扫描 go list -m all 不含私有域
```

- [ ] **Step 1: 写扩展 E2E 故障矩阵与边界/负面测试（先失败）**

- `TestE2EFaultMatrix`（真实二进制，按 test design 第 6.2 节）：对 imap/ews/graph 分别运行子测试/配置 profile 0/1：
  - `pre_auth_connect.reject_rate=1`：连接被关闭且读取 0 字节；`slow_greeting=60..60`：首字节时间下界 ≥50ms；`connect.reject_rate=1`：认证成功后连接终止（IMAP `* BYE`/关闭；EWS/Graph 连接中断/非成功响应）；`connect.slow_greeting=60..60`：成功响应延迟 ≥50ms。
  - `command.delay_min_ms=max_ms=40`：单条认证后命令/请求耗时 ≥30ms；`command.error_rate=1`：IMAP tagged `NO [UNAVAILABLE] injected command error`、EWS `ErrorServerBusy`、Graph 429 `TooManyRequests` + `Retry-After: 1`。
  - `network.reset_rate=1` / `network.close_rate=1` / 两者同时 1：IMAP 连接断开/EOF，EWS/Graph 请求连接中断无 200 响应，reset 优先（可用客户端看到 reset vs EOF 或日志/指标区分）。
  - `body_transfer.bytes_per_sec=20000`：50KB 正文经三协议读取，总耗时下界 ≥1.5s，且字节/大小仍精确；`bytes_per_sec=0` 快速返回。
  - `domains` 按域名覆盖：同一 server 同时配置 `a.test` profile reset=1、`b.test` 默认 0，用两个用户登录/请求验证只有 a.test 被注入；等待热加载改变 profile 后行为变化（轮询）。
  - `initial_mail` bucket 固定 count/size、`new_mail` burst_probability=1 且 rate 高：三协议之一读取后验证数量/范围/突发 2..10（用轮询和上限，不依赖精确随机位置）。
- `TestE2EResourceAndSecurityEdges`：IMAP APPEND 超上限返回 `NO [TOOBIG]`；EWS/Graph 请求 body 超过 8MB 返回 413/错误且连接可继续（或关闭后重连正常）；Graph `$top=1001`/batch 21/非法 JSON/非法 query 400 且不崩溃；请求头注入/超长 query 被拒绝或安全处理；关闭订阅/连接后重复请求压力下进程 RSS 不异常（可用多次循环+存活检查，不做脆弱 RSS 精确断言）。
- `TestE2EFaultCleanup`：对 fault hang 连接发送 SIGTERM，进程在 `shutdown_timeout` 内退出且无残留子进程；对 EWS GetEvents/IMAP IDLE 断开后检查 `/metrics` active connections 归零（轮询）。

- [ ] **Step 2: 运行新测试确认失败**

Run: `make test-e2e`；Expected: FAIL（fault matrix/负面用例未实现或行为缺失）。

- [ ] **Step 3: 实现 fuzz 种子与测试目标、负面边界、Makefile 与文档**

为四个 fuzz target 加种子语料并保证 `go test ./...` 下种子用例通过；在 `internal/server/negative_test.go` 或协议包补资源上限/畸形请求测试；写 `docs/testing.md` 说明各层测试、如何跑 E2E/fuzz/bench、flaky 处理原则和人工真实客户端 smoke 步骤（Thunderbird/Outlook CLI/curl 示例，不作为自动门禁）。

- [ ] **Step 4: 最终门禁运行与提交**

Run:
```sh
make test
make test-e2e
go test ./... -run '^$' # 可选快速编译
go test ./internal/core/messagegen ./internal/protocol/graph ./internal/protocol/ews ./internal/protocol/imap -run 'Fuzz' -count=1
make check
```
Expected: 全部通过；`make check` 中 `go list -m all` 不含 `ksogit`/私有仓库；`go vet ./...` 无输出；race 无竞态；E2E 无跳过核心用例。若某时间阈值在 CI 抖动，只允许按 test design 的“留足余量/轮询截止”调整阈值，不得删断言或改成固定 sleep。`git add -A && git commit -m "Expand fault E2E, fuzz and quality gates"`。最终检查 `git status` 干净；本地提交即可，不自动 push。

---

## Self-Review Notes

- Spec 1.1/1.2 目标与非目标：Task 1–19 覆盖；非目标不做日历/联系人/外部 SMTP/持久化。
- Spec 2 架构与依赖：Task 1 go.mod、Task 10 local fork；`internal/metrics` 为共享计数器补充包，`internal/testutil` 仅测试辅助。
- Spec 3 数据模型/生成/变更：Task 4 changes、Task 5 messagegen、Task 6 mailbox、Task 8 scheduler。
- Spec 4 协议：Task 10–11 IMAP、Task 12–13 EWS、Task 14–15 Graph；TLS Task 3+16+18。
- Spec 5 配置：Task 2（含 YAML schema、默认、合并、校验、热加载） + Task 18 E2E 热加载。
- Spec 6 故障注入：Task 9 原语 + Task 11/12/14/17 协议映射与进程内矩阵 + Task 19 黑盒故障矩阵。
- Spec 7 CLI/管理/日志：Task 1 骨架 + Task 16 + Task 18/19 E2E CLI/观测/脱敏。
- Spec 8 测试/验收：每 task 单测 + Task 17 进程内跨协议/故障/内存门禁 + Task 18/19 黑盒 E2E、fuzz、资源边界与质量门禁；完整测试设计见 `2026-12-22-email-mock-server-test-design.md`。
- Review Focus 每项都在对应 task 有明确测试步骤（含 Task 18/19 黑盒复核）；未发现 spec 空白需求。
