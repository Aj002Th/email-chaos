# 测试说明

测试分层：

- 单元测试与服务内协议契约测试：`make test`（`go test ./...`）或 `make race`（`go test -race ./...`）。
- 端到端黑盒测试：`make test-e2e`（编译并启动真实 `mail-chaos serve` 进程，独立客户端通过网络访问 IMAP/EWS/Graph/admin）；`make test-e2e-race` 使用 `-race` 构建的二进制。
- 模糊测试：`make test-fuzz` 对 messagegen、Graph filter、EWS XML 进行短时 fuzz；种子语料随常规 `go test` 执行。
- 基准与内存：`make test-bench`；另有显式分配断言测试 `TestStreamingReadChunksAllocs`。
- 覆盖率：`make coverage`。
- 完整检查：`make check`（单元 + race + vet + e2e + 私有依赖扫描）。

不稳定性处理：故障测试只使用概率 0/1；时间延迟留出余量；等待使用轮询截止而非固定 sleep。若失败请先复现根因再修复，不放宽断言掩盖问题。

人工真实客户端 smoke（可选，非自动门禁）：用示例配置启动 `./mail-chaos serve -config config.example.yaml`，用 Thunderbird/Outlook 或 `openssl s_client`/`curl` 验证 TLS 指纹、IMAP 登录列表、EWS Basic 请求与 Graph Bearer 请求。
