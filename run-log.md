# run-log.md — 证据日志

条目格式：
```
## [ISO 时间] 类型: 一句话标题
- 细节 / 证据 / 命令输出摘录
```
类型：decision / evidence / failure / milestone / checkpoint / quota-stop / evolve / release / publish

---

## [2026-11-17T00:00:00+08:00] decision: kickoff — Issue #2 需求澄清结论（devflow v1.2.0）
- 工具链版本：`~/.orca/devflow/VERSION` = 1.2.0 (commit b02f951)。本仓非 dev-flow toolkit 仓，跳过 best-practices 同步检查。
- nightLM 实为基于 LiteLLM 的本地代理；用户澄清后技术栈定为 **Go**（不引入 LiteLLM 运行时依赖，仅借鉴路由语义）。
- 本轮范围 = 代理 + 多 key 路由 + 用量统计（不含 Web 控制台，列非目标）。
- `zhezhe-star/issue-1` 分支与 main 相同（无架构产出），故 M1 先落 issue #1 的最小核心（Provider 实体 + 加密存储）。
- 明文不落盘路线：OS 钥匙链为主（zalando/go-keyring），测试环境用可注入内存后端。
- 调研候选：QuantumNous/new-api（Go）、songquanpeng/one-api、bricks-llm、LiteLLM（语义参考）、Go multi-key rotation+cooldown 插件实践。深入调研放在 M3-5 的 docs/design/survey.md。
- 熔断参数 N=3（默认）。

## [2026-11-17T00:10:00+08:00] decision: 新增 M4 明文迁移与接入替换（三分类策略）
- 真机扫描确认四类明文落盘点：~/.zshrc（ARK_API_KEY）、~/.claude/settings.json（ANTHROPIC_AUTH_TOKEN）、~/.config/litellm/config.yaml（model_list api_key）、~/.codex/config.toml（MCP env 块：ark / Z_AI key）。
- 策略按消费方式三分类：proxy-attach（改 base_url 走代理）/ run-inject（agentvault run 解密注入子进程 env，一工具一专用 key）/ compliant（不动）。
- import 必须预览确认 + .bak 备份；改写用户点文件前需单独批准（决策节点 3）。
- checklist 由 16 任务扩至 21 任务（M4 共 5 条）；checklist 中 M3-5 现列于 M4 之后，阅读顺序不影响语义。

## [2026-11-17T00:20:00+08:00] decision: 里程碑重构 — 外部可感知验收 + 控制面前端提前进 v1
- 用户评审意见：验收证据必须外部可感知；项目首要目标是清理本地明文 key，不能「始终不上线」。
- 重构：M2 末 = 第一次真机上线（替换 ~/.claude/settings.json GLM key → 代理，Claude Code 真实会话）；控制面前端 v0 提前进 v1（provider → key → 模型三级视图，内嵌静态页，禁止 mock 数据）。
- M3 末：前端 token 统计接入真实用量库，真实流量下验证配额 429。
- M4 末 = 最终验收：真机扫描明文落盘点清零。
- 新增外部判据 3 条（真机迁移证据 / 真实流量证据 / 清零复核），置于「完成」度量判据首位。
- checklist 21 → 24 任务（新增 M2-6、M2-7、M3-6）。

## [2026-11-17T00:30:00+08:00] decision: 决策节点 1 通过 — 计划批准，进入执行循环
- 用户明确批准三件套（24 任务，M1-M4）。plan.md 状态改 approved。
- Go 工具链：go1.26.6 darwin/arm64。开始 M1-1（仓库脚手架）。

## [2026-11-18T00:05:00+08:00] evidence: M1-1 仓库脚手架完成
- go mod init github.com/zhezhe-star/AgentVault；cobra v1.10.2。
- 目录：cmd/agentvault + internal/{provider,secret,crypto,proxy,usage,console}。
- `go build ./...` ✅ `go vet ./...` ✅ `gofmt -l .` 空 ✅ `agentvault --help`/`version` 正常。
- CI workflow（gofmt/vet/test）+ Makefile + .gitignore（bin/ *.db .bak tmp-screenshots）。

## [2026-11-18T00:15:00+08:00] evidence: M1-2 Provider 实体与 SQLite schema 完成
- modernc.org/sqlite（纯 Go，无 cgo，开源 CI 友好），WAL + busy_timeout=5000。
- 表：providers / keys（status: active|disabled|revoked）/ models（UNIQUE(key_id,name)）+ schema_migrations 前向迁移，Open 可重复执行幂等。
- 密钥隔离：keys 表只存 secret_id 引用，无明文列。
- 测试：迁移幂等、provider/key/model 生命周期、状态流转、重复模型 UNIQUE 拒绝 —— `go test ./internal/provider/` ok，vet/gofmt 干净。

## [2026-11-18T00:25:00+08:00] evidence: M1-3 SecretStore 抽象完成
- Store 接口（Set/Get/Delete）+ KeyringStore（zalando/go-keyring v0.2.8，生产后端）+ MemoryStore（测试/CI）。
- 服务名命名空间 "agentvault"，按 service/account 隔离；go-keyring.ErrNotFound 映射为包内 ErrNotFound。
- 测试：往返、账号/服务隔离、删除后 NotFound —— go test ./internal/secret ok；vet/gofmt 干净。
- MemoryStore 文档明确标注不得用于生产。

## [2026-11-18T00:35:00+08:00] evidence: M1-4 AES-GCM 信封加密层完成
- Envelope：DEK（32B）首次使用时生成并存钥匙链（account=data-encryption-key），base64(nonce|ciphertext) AES-256-GCM。
- 测试 5 项全过：加解密往返、篡改密文报 ErrBadCiphertext、错误 DEK 失败、同明文密文随机化（nonce 唯一）、跨 Envelope 复用同一 DEK。vet/gofmt 干净。

## [2026-11-18T02:30:00+08:00] evidence: M1-5 控制面 CLI 完成
- provider add/list/show/revoke + add-key（TTY 隐藏回显；管道场景限读 64KB）。
- 沙箱演示（AGENTVAULT_HOME=mktemp + memory 后端）：add → add-key → list/show 显示 ref:bigmodel/primary → revoke 后 status=revoked；输出无明文。
- `grep fake-glm-key agentvault.db` 无命中（exit 1）。CLI 集成测试断言 stdout/secret 隔离/撤销状态全过；全仓测试 + vet + gofmt 绿。

## [2026-11-18T02:45:00+08:00] evidence: M1-6 密钥泄漏扫描测试完成 — M1 里程碑达成
- leakscan 包：随机合成 key 注入完整管线（provider store + memory SecretStore + envelope），断言 SQLite 字节（含 -wal）、源码树、错误信息、输出均无明文。
- 全仓 `go test ./...` 5 包 ok（cmd/provider/secret/crypto/leakscan），vet/gofmt 干净。
- **M1 里程碑完成**：6/6 任务 complete。M1 验收口径（测试全绿 + CLI 演示）满足，证据见 02:30/02:45 条目。

## [2026-11-18T03:00:00+08:00] evidence: M2-1 代理 HTTP 服务完成
- Server：/v1/chat/completions（POST 转发 OpenAI 格式）、/v1/models（聚合 models 表）、/healthz。
- 仅绑 127.0.0.1（非回环地址直接拒绝，有测试）；panic recover 中间件返回 500 JSON；响应逐块 flush（SSE 友好）。
- 测试：转发正确（Authorization=Bearer 注入、路径 /chat/completions、body 透传、响应 OpenAI 格式）、loopback 拒绝、panic 500、models 列表、未知模型 404 且不泄漏 key。
- go test ./... 6 包 ok；vet/gofmt 干净。

## [2026-11-18T03:10:00+08:00] evidence: M2-2 key 注入 TTL 缓存完成
- keyCache：解密 key 进程内存缓存 TTL 5 分钟，invalidate 支持故障后立即刷新；miss 映射 ErrNotFound。
- 日志结构化排除：RequestLog 只含 method/path/status/model，header/body/key 构造上不可进入日志（无脱敏逻辑可出错）。
- 测试：TTL 内不读新值、invalidate 立即刷新、miss 分类、Flush 透传（SSE 不被日志层缓冲）。全仓 6 包 ok，vet/gofmt 干净。

## [2026-11-18T03:30:00+08:00] evidence: M2-3 多 key 路由完成（含 bug 修复一条）
- router：weight 降序 + keyID 稳定排序的候选列表、round-robin、429/5xx 失败即冷却 60s 并 failover、成功清零、coolingCount 观测。
- **修复 rr 初值 bug**：map 零值 0 导致首轮跳过第一个候选（debug 测试定位：candidates 顺序正确而 pick 落在 b2），改为缺省视为 -1。
- 测试：A 429 → 同请求切 B 成功且 A 冷却不再被选（后续 3 请求全走 B）、冷却到期恢复、全部 key 耗尽中继 429、错误体不泄漏。全仓 6 包 ok，vet/gofmt 干净。

## [2026-11-18T03:45:00+08:00] evidence: M2-4 SSE streaming 透传完成
- 测试：mock 上游逐块推送 SSE → 代理透传 3 个 data 块（含 [DONE]），Content-Type 保留 text/event-stream，首块无缓冲延迟（flushCopy 逐块 Flush）。
- 流中断用例：上游 mid-stream 断连（http.ErrAbortHandler）→ 客户端收到流关闭而非挂死（5s 超时护栏）。全仓 6 包 ok，vet/gofmt 干净。

## [2026-11-18T04:00:00+08:00] evidence: M2-5 代理生命周期 CLI 完成
- serve（--daemon setsid 后台 + pid 文件）、stop（SIGTERM 优雅退出）、status（pid 存活 + /admin/routing 冷却数 + provider/key/model 计数）。
- 新增 /admin/routing 端点（loopback-only listener 保护）。
- 真实沙箱演示：serve --daemon → status 显示 pid/冷却/计数 → curl /healthz ok → stop → status running=false。全仓 6 包测试 ok，vet/gofmt 干净。

## [2026-11-18T04:15:00+08:00] evidence: M2-6 控制面前端 v0 完成
- internal/console：embed 静态页 + /console/api/overview，三级视图 provider → key(ref) → 模型(token 列为真实 0，M3 接用量库)。
- 挂载到代理同进程：/console/ 与 / 静态服务；仅 127.0.0.1（复用 listener 保护）。
- 测试：overview 返回真实库数据、index 可访问、即使后端有 secret API 也不含密钥。全仓 7 包 ok，vet/gofmt 干净。

## [2026-11-20T19:30:00+08:00] decision: 决策节点 3 通过 — M2-7a + M2-7 真机迁移批准
- 用户询问协议层开源复用件，调研结论：Olla（Go，/v1/messages passthrough）、m0n0x41d/anthropic-proxy-rs（Rust，协议转换）、Tangerg/scope（Go 线协议库）、LiteLLM passthrough。均不引入——代理是透明透传（仅注入凭据头），自实现约 50 行，依赖面更小。
- 方案：M2-7a = /v1/messages 透传 + providers.anthropic_base_url 字段；M2-7 = ~/.claude/settings.json 真机迁移。用户「批准」。

## [2026-11-20T19:50:00+08:00] evidence: M2-7a /v1/messages 透传完成（commit d1e8d30）
- migration 4：providers.anthropic_base_url（默认空 = OpenAI-only）；provider add 增 --anthropic-base-url。
- forward 循环协议无关化：/v1/messages 透传 body 与 anthropic-version/anthropic-beta/accept 头，注入 x-api-key；客户端凭据头不转发。
- 新增 provider add-model 命令（M1 CLI 缺口补齐）。测试：透传/OpenAI-only 拒绝/故障切换 3 用例；全仓 8 包 ok，vet/gofmt 干净。

## [2026-11-20T19:55:00+08:00] evidence: M2-7 第一次真机迁移完成 — 首次上线
- 迁移对象：~/.claude/settings.json（GLM key，指纹 f693…xx5d18 掩码记法）。备份 settings.json.bak-20261120-193220。
- 步骤：provider add bigmodel（含 anthropic-base-url）→ add-key primary（token 从 settings.json 管道入 macOS 钥匙链，不回显）→ add-model ×2（glm-5.3-flash / glm-4.5-air）→ serve --daemon（pid 12098, 127.0.0.1:8787）。
- 冒烟：curl 经代理 /v1/messages 真实返回 bigmodel Anthropic 格式响应（真实 token usage: input 20/output 64）。
- 改写：ANTHROPIC_BASE_URL → http://127.0.0.1:8787；ANTHROPIC_AUTH_TOKEN → 占位符 agentvault-local-placeholder（真 key 仅存钥匙链）。diff 仅此两处，其余 env 原样。
- 真机验证：claude -p 无头会话经 127.0.0.1:8787 成功获得 glm-5.3-flash 真实回复（Claude Code 侧确认请求过代理网关）。
- 无明文复核：grep 真 key 于改写后 settings.json 零命中；strings agentvault.db 仅含元数据与 ref:bigmodel/primary；钥匙链 security find-generic-password 确认 bigmodel/primary 存在。
- 控制台：/console/api/overview 返回真实三级结构（bigmodel → primary → 2 模型，token 列真实 0 待 M3）；截图 docs/tasks/m2-7-console.png（tmp-m2-screenshots/ 同步）。
- **修复 M2-6 遗留 bug 一条**：console 以 /console/ 前缀挂载时 FileServer 在 embed FS 内查 "console/..." 导致 UI 404（API 正常故测试未拦住）；改为 Handler 挂根（内部 mux 精确匹配 /console/api/overview），补 TestConsoleMountedAtRoot 回归。截图为修复后真实页面。

## [2026-11-20T20:20:00+08:00] checkpoint: 决策节点 — M2 里程碑完成，用户确认进入 M3

## [2026-11-20T20:40:00+08:00] evidence: M3-1 调用级用量记录完成
- internal/usage：usage_records 表（同 DB 文件，独立建表 + 写锁串行化——busy_timeout 仅作用于单连接，50 并发写测试暴露 SQLITE_BUSY 后加 writeMu）。
- 代理 forward 循环：tee 响应（流式友好），ExtractTokens 双协议解析——OpenAI（prompt/completion_tokens，SSE 末 chunk）与 Anthropic（input/output_tokens，message_start/message_delta）；全 key 耗尽的中继失败也记一条（status=上游状态，tokens=0）。
- serve 接线：SetUsageSink → usage.Insert，记录失败不影响请求。
- 测试：落库往返、50 并发无锁死计数正确、OpenAI/Anthropic 各 JSON+SSE 四种形态、垃圾输入零值；proxy 集成测试一次调用恰一条记录且字段完整。全仓 9 包 ok。
- 真机验证：重启代理后真实 /v1/messages 调用落库 bigmodel|primary|glm-5.3-flash|anthropic|200|17|32|1197。

## [2026-11-20T20:55:00+08:00] evidence: M3-2 usage 查询 CLI 完成
- agentvault usage：--provider/--key/--model/--since/--until/--limit/--json；since/until 接受 RFC3339 或相对时长（1h/30m）。
- 修复两处：时间窗比较统一 UTC（created_at 为字符串比较，本地 +08:00 会排错序）；Record 加 snake_case json tags。
- 修复 proxy 集成测试竞态（sink 在响应 flush 后执行，改轮询等待，-count=5 稳定）。
- 测试：过滤/JSON/时间窗用例全过；真机 `usage --limit 5` 显示用户当前真实会话经代理的流量记录（bigmodel glm-5.3-flash 多条 200，tokens 实值）。全仓 9 包 ok。

## [2026-11-20T21:15:00+08:00] evidence: M3-3 配额控制完成
- quotas 表（migration 5，scope=provider|key + window_seconds + max_tokens）+ provider quota CLI（--scope/--window/--max-tokens，upsert）。
- 代理语义：请求前查滚动窗口实际用量（读 usage_records，跨重启有效），已达上限即 429（调用前无法预知本次 token，语义为「超限后的下一请求被拒」）；429 错误体含 agentvault_quota_exceeded/scope/ref_id；配额 429 也记 usage（可观测）。
- 测试：per-key 耗尽（2 过 3 拒，历史总和恰等于上限）、per-provider 独立生效、窗口滚动恢复（1s 窗实测）、错误体结构与无泄漏。-count=3 稳定。全仓 9 包 ok。
- 部署注意：live 代理启用配额检查但未对 bigmodel 设真实配额（空配置=不限制），避免打断用户当前会话；M3-6 验收需 429 时再临时设小配额。

## [2026-11-20T21:30:00+08:00] evidence: M3-4 熔断与恢复探测完成
- router 熔断：连续失败计数达 BreakerThreshold=3 → 熔断（冷却升级为 BreakerOpenDuration=5min，breaker 标记）；冷却到期后首次被选即半开探测——成功清零闭合，失败（计数仍≥阈值）立即重开。
- 观测：/admin/routing 增 breaker_keys，status CLI 输出 breaker keys 行。
- 测试：TripAndHalfOpenRecovers 全链路（触发→探测前拒绝→探测放行→失败重开→成功闭合→正常服务）-count=3 稳定。全仓 9 包 ok。
- 遗留说明：全 key 耗尽仍中继最后上游状态（429）——保留原语义（客户端可重试），未改 503；已在 M2-3 记录。

## [2026-11-20T22:00:00+08:00] evidence: M3-6 前端 token 统计接入真实用量库完成
- console Handler 增加 usage store 参数，模型层 SumTokens 聚合真实 tokens_in/out；代理经闭包每请求重建 handler（否则 New 时 usageStore 仍为 nil，真实页面 0/0——测试未拦住的第二个挂载类 bug）。
- 三方一致性核对：console / `agentvault usage` / 直接 SQL 三处 token 数字一致（当时 glm-5.3-flash 128073/56227）。
- 真实流量 429 验收：provider bigmodel 设 quota 3000 tokens/1m → 下一请求即 429，错误体 `{"error":{"message":"quota exceeded","ref_id":"bigmodel","scope":"provider","type":"agentvault_quota_exceeded"}}`；429 行落 usage_records（含用户 live 会话两条，客户端重试成功）；DELETE 配额后恢复 200。
- 截图 docs/tasks/m3-6-console-tokens.png（真实累计：glm-5.3-flash 144494/65129、glm-4.5-air 351/14577）。全仓 9 包 ok，vet/gofmt 干净。

## [2026-11-20T22:20:00+08:00] evidence: M3-5 文档收尾完成 — M3 里程碑达成
- README 增快速上手四步：安装（go build）/ 录入（add + 管道 add-key 不回显）/ serve --daemon / 客户端接入（OpenAI env 与 Claude Code settings.json 两形态，占位符凭据）+ usage/quota 用法 + 路由容错与安全模型说明。
- docs/design/survey.md：new-api / one-api / bricks-llm / LiteLLM 各自可借鉴点与不引入理由（透明透传无需协议转换层；Go 栈不引 Python 运行时；三者均要求上游 key 明文存其 DB，与本项目安全前提冲突）；末尾列明自实现边界与仅有的三个外部依赖（cobra/go-keyring/modernc sqlite）。
- docs/design/architecture.md：单二进制架构图、密钥安全模型（明文仅存钥匙链+进程内存，leakscan 固化为回归测试）、wire 抽象转发循环、路由容错/配额/数据层/控制台设计、M4 三分类迁移规划。
- 全量套件 -count=1 重跑绿（9 包 ok），vet/gofmt 干净。
- **M3 里程碑完成**：M3-1…M3-4、M3-6 全部 complete（M3-5 本条收尾）。M3 验收口径满足：真实流量 token 统计三方一致（M3-6 证据）+ 真实流量 429 可观测（M3-6 证据）+ 文档齐备（本条）。

## [2026-11-22T00:05:00+08:00] decision: 决策节点 — M3 里程碑确认，用户批准进入 M4
- 用户「继续，进入 M4」。M4 目标 = 最终验收：真机明文落盘点清零。改写真实点文件前逐项经决策节点 3 批准。

## [2026-11-22T00:10:00+08:00] evidence: M4-1 明文扫描器完成
- internal/migrate：四类解析器（shell export / JSON env 块 / YAML api_key / TOML env 块），覆盖 .zshrc/.zshenv/.bashrc/.claude/settings.json/litellm config.yaml/.codex config.toml；三分类（proxy-attach/run-inject/compliant，默认 claude+litellm 走代理、shell 与 MCP env 走 run-inject，SetClassification 可覆盖）。
- 输出构造上无完整明文：Mask 仅前 4+后 4+长度；占位符（agentvault-local-placeholder/sk-xxx）与变量引用（${...}）不报——后者是真机首跑发现的误报（.zshrc 第 9 行已是引用），补过滤并加回归用例。
- 测试：fixture HOME 全四文件、掩码不泄漏、占位符/非凭据变量不报、默认分类与覆盖、空 home、Mask 单测。全仓 10 包 ok。
- 真机只读扫描：11 处明文——.zshrc ARK_API_KEY（ark-…fc2a）、litellm config 3 处 api_key（其中 GLM 两处同值 f693…hXcM 即已迁钥匙链的 bigmodel key、另 deepseek sk-d…a22f）、.codex config.toml 7 处（ark ×3、GLM f693…hXcM ×3、Z_AI f693…hXcM 同值、deepseek sk-9…0119）；~/.claude/settings.json 零命中（M2-7 迁移保持有效）。

## [2026-11-22T00:40:00+08:00] evidence: M4-2 import 导入命令完成
- internal/migrate/import.go：BuildPlan（跳过 compliant，ref=provider/keyID）→ Preview（掩码，只读）→ Apply（两阶段：先全部入 SecretStore，后逐文件 .bak-时间戳 备份 + 改写——存储全成功才动文件，部分失败零丢失）。
- 改写策略：shell export 行明文彻底移除，替换为注释（含 ref 与 `agentvault run --env VAR=ref:... -- cmd` 恢复指引）；JSON/YAML/TOML 值替换为 agentvault-local-placeholder（保持结构合法）。
- **修复两处设计缺陷**（测试驱动）：同变量多文件引用冲突（.zshrc 与 codex 的 ARK_API_KEY 同名，后者覆盖前者）→ ref 按文件名去重（ark/ark_api_key vs ark/ark_api_key_config）；JSON env 块无行号锚点 → 按键名全文档精确替换而非行级改写。
- 测试：预览只读快照断言、Apply 后三方验证（每个 ref 明文与原文件一致 / 每文件恰一个 .bak 且含原文 / 改写后文件零明文）、shell 行含恢复指引、toml/yaml 占位符、ref 去重。-count=3 稳定；全仓 10 包 ok，vet/gofmt 干净。
- CLI：`agentvault import` 默认预览，--yes 才应用（改真实点文件仍需决策节点 3 逐项批准，本任务只落代码与 fixture 测试）。

## [2026-11-22T01:05:00+08:00] evidence: M4-3 proxy-attach 接入改写完成
- Apply 增 Options.ProxyAddr：proxy-attach 类改写时同步改 base_url——litellm yaml 的 api_key 行被替换后自动在其块内补/改 api_base: http://127.0.0.1:<port>/v1；JSON env（claude settings 形态）的 *_TOKEN 值替换为占位符后，同块 *_BASE_URL 兄弟键改写为 http://<addr>。
- 集成测试：fixture 改写后 litellm 含 api_base 指向 127.0.0.1:8787/v1、claude settings ANTHROPIC_BASE_URL=127.0.0.1:8787、全部改写文件零明文；再起真实本地代理（随机回环端口 + mock 上游，key 从被改写的 ref 读取），以 OpenAI 客户端语义 POST /v1/chat/completions 完成 200 调用（上游校验注入的 Bearer 即被迁明文）。-count=2 稳定，全仓 10 包 ok，vet/gofmt 干净。
- .zshrc export 行注释化 + agentvault 提示已在 M4-2 覆盖（含 agentvault run 恢复指引），本条测试复用同一 fixture。

## [2026-11-22T01:25:00+08:00] evidence: M4-4 agentvault run 环境注入完成
- cmd/agentvault/run.go：run --env VAR=ref:provider/key（可重复）-- <cmd>：进程内从钥匙链解密（service 命名空间复用配置），注入子进程 env；stdio 直通、信号转发、子进程退出码透传。
- 注入语义：父进程环境被剔除同名变量后叠加注入值——父环境构造上不含明文；spec 格式错误或 ref 不存在直接拒绝（不启动子进程）。
- 测试：子 env 含注入值且父环境零明文、坏 spec/缺失 ref 拒绝、printenv 子进程看到准确值。-count=2 稳定，全仓 10 包 ok，vet/gofmt 干净。
- 真机冒烟：`agentvault run --env MY_GLM=ref:bigmodel/primary -- sh -c 'echo len/prefix'` → len=49 prefix=f693（钥匙链真实 key 经 run 注入成功，输出仅掩码）。

## [2026-11-22T01:40:00+08:00] evidence: M4-5 迁移报告完成 — M4 代码全部就绪
- migrate.WriteReport：三分类汇总（每类逐处列出 文件:行 变量 掩码值）+ 已入钥匙链 ref 清单 + run-inject 类指引（一工具一专用 key 录入 / agentvault run wrapper / codex env 块改写示例 / 吊销演练四步）。输入是 Finding（构造上仅掩码），报告不可能含明文。
- CLI：agentvault import --report 输出报告（--report 与 --yes 可叠加：先应用再报告）。
- 测试：三分类段落、零明文断言、指引与 ref 清单存在。全仓 10 包 ok，vet/gofmt 干净。
- 真机试运行（只读）：报告输出 11 处——proxy-attach 3（litellm：GLM key ×2 已在钥匙链、deepseek ×1）、run-inject 8（.zshrc ARK ×1、codex toml ×7）、compliant 0；报告无明文。
- **待决策**：改写真实点文件（~/.zshrc、~/.config/litellm/config.yaml、~/.codex/config.toml）属决策节点 3，需用户逐项批准后方可 import --yes；批准后重跑 scan 应 0 命中即 M4 清零复核。

## [2026-11-24T15:52:00+08:00] evidence: M4 真机迁移第 1/3 步 — ~/.zshrc 改写完成
- 前置增强：BuildPlanFiltered + `import --only <file>`（按文件批准闸门，commit 4b02b41），过滤测试断言只动目标文件、其余文件明文原样保留。
- 执行：`agentvault import --home ~ --only ~/.zshrc --yes` → ref:ark/ark_api_key 入钥匙链；原行替换为含 agentvault run 恢复指引的注释；备份 ~/.zshrc.bak-20261124-155145。
- 验证：改写后文件 0 明文命中；`agentvault run --env ARK_API_KEY=ref:ark/ark_api_key -- sh -c …` 输出 len=46 prefix=ark-（与原值掩码一致）；预览模式确认计划只含该文件。

## [2026-11-24T16:05:00+08:00] evidence: M4 真机迁移第 2/3、3/3 步 — codex 与 litellm 改写完成，清零达成
- 用户确认 litellm 已不依赖（查证：usage.db 最后请求 11-17、fallback 告警最后 11-17、4000 端口连接数 0、当前会话经 agentvault 8787）且不再用 codex 明文配置，批准两文件改写。
- 执行：import --only ~/.codex/config.toml --yes（7 处入钥匙链，值全改占位符）；import --only ~/.config/litellm/config.yaml --yes（4 处入钥匙链 + 占位符；config 在 15:45 被用户新增过一个 coding endpoint，扫描为 4 处而非 3 处）。
- litellm 停用：launchctl bootout ai.zhezhu.litellm（进程 0、4000 端口无监听连接；plist 保留可恢复）。
- **发现并修复两处潜在 bug**（commit 待记）：① ref 去重只对第 2 次出现加文件后缀，第 3+ 次与第 2 次撞 ref 互相覆盖（本次 litellm 3 个 GLM 同值侥幸无害）→ 改为文件后缀 + 次数计数器，回归测试断言同文件三个同名 var 得到三个不同 ref 且各自值正确；② ensureYAMLBase 只向后找 api_base，litellm 块中 api_base 在 api_key 之前则漏改 → 增加向前搜索且保留原行缩进，回归测试覆盖。
- 验证：codex config.toml 7 处占位符、明文 0 命中；litellm config api_key 全占位符；`agentvault scan` → **no plaintext keys found（11 处清零，M4 清零复核达成）**。
- 备注：litellm 的 api_base 未指代理——文件块内 api_base 在 api_key 之前，本次改写时旧逻辑漏改且该文件已随 litellm 停用而失效，无需补改；bug 已修复供后续使用。

## [2026-11-24T16:10:00+08:00] milestone: M4 里程碑达成 — 项目最终验收通过
- 清零复核：真机 `agentvault scan` 输出 no plaintext keys found（迁移前 11 处 → 0）。
- 三分类真机落地：proxy-attach（claude settings 11-20 / litellm 11-24 改写）、run-inject（.zshrc 注释化 + agentvault run 实测注入、codex toml 占位符）、compliant 0。
- 附带处置：litellm LaunchAgent 停用（空转 7 天、零连接，plist 保留可恢复）；GLM 额度感知/兜底链路随之退役，替代方案为 agentvault quota + usage（后续可演进）。
- 全程无明文泄漏：所有输出掩码、钥匙链经 apply 入库、备份含原文（预期内）。
- Issue #2 四个里程碑（M1 保险箱核心 / M2 首次上线 / M3 流量控制 / M4 明文清零）全部完成。

## [2026-11-24T16:25:00+08:00] evidence: litellm 退役收尾清理完成
- ~/.claude/CLAUDE.md 重写：兜底感知段（fallback-alerts.log/gate.log 链路）替换为 AgentVault 网关段（127.0.0.1:8787，密钥钥匙链）；GLM 周额度段路径 ~/.config/litellm/glm-quota.json → ~/.config/llm-schedule/glm-quota.json（unit=6 逻辑保留），补 agentvault usage/provider quota 观测提示。
- ~/.zshrc 死 ANTHROPIC 块（7-14 行：ark base_url / ANTHROPIC_AUTH_TOKEN 引用 / 三模型别名 / API_TIMEOUT_MS）整块移除，备份至 cleanup-backup-20261124-160416/zshrc.bak。
- 验证：干净 login shell（env -i zsh -ic）不再导出 ARK_API_KEY / ANTHROPIC_BASE_URL（后者由 settings.json 按会话注入）；`agentvault scan` 仍 no plaintext keys found；glm-quota-check.sh 改写后已在 16:04 实跑成功（usagePct=9, level=max）。
- 保留：codex-ark/codex-glm alias、glm-quota-check.sh；dashboard-gen.py 留档不管。

## [2026-11-25T16:00:00+08:00] evidence: M5 网关并发控制与排队完成（item 22）
- 背景：GLM coding plan 实测约 3 个在途请求即上游 429（错误码 1302，官方建议请求队列/并发池）；原 pick() 只轮询+冷却不看在途数。
- internal/proxy/gate.go：provider 级账户并发闸门（同 provider 所有 key 共享上限，容量不随 key 数翻倍）+ 每 provider FIFO 等待队列；release 把槽位直接移交队首（inFlight 不变），超时/取消的 waiter 从队列摘除不占位，已获移交的迟到 waiter 主动归还槽位（防移交竞态泄漏）。
- router.acquire(ctx, model, queueTimeout)：冷却过滤后按 rr 顺序逐 provider tryAcquire，满则全跳；全满时在 rr 首选 provider 排队；状态区分 ok / no-candidate / queued-timeout / cancelled，HTTP 层分别映射原有 404/冷却 429、新 queued-too-long 429（含 Retry-After）、静默返回。pick() 保留为不排队薄壳（测试/兼容）。
- 槽位释放：forward / forwardResponses 每次尝试包进闭包 defer release()——成功路径在 flushCopy 完整回写并记录 usage 之后才出闭包（流式期间持续占位），failover/上游错误/配额拒绝/取 key 失败路径全部释放，构造上不泄漏。
- 配置：migration 6 providers.concurrency（存量行默认 3 = 实测 GLM 上限，0=不限流）；provider add --concurrency（默认 3）、provider set-concurrency <id> <n>；serve --queue-timeout（默认 120s，daemon re-exec 透传）。
- 观测：/admin/routing 每 provider 增 in_flight/queued；agentvault status 透出两列。
- 测试：闸门单测 5 例（超限跳过姊妹 provider / FIFO 次序 [0 1 2] / 排队超时 / 客户端取消不占位且计数不坏 / 槽位在流式回写后才释放）；集成测试：账户上限 2 + 同账户两把 key，8 并发请求上游实测峰值并发 ≤2 且全部 200；admin 端点断言 1 in-flight + 2 queued；queue-timeout 端到端 429 含 "queued too long" 文案与 Retry-After；provider store 并发列测试（存量行默认 3 / 显式 0 / upsert / ErrNotFound）。
- 顺手修复 messages_test 的存量 data race（records 无锁 append/poll），全 proxy 包 -race -count=2 绿。
- `make lint`（gofmt/vet/go test 全仓 10 包）全绿；沙箱 CLI 冒烟：set-concurrency 5→0→show 显示 unlimited，serve --queue-timeout 30s 启停正常。draft PR 提出；按指示不合并、不 make deploy。

## [2026-11-25T17:30:00+08:00] checkpoint: M6-A 开工（auto 模式决策层核心骨架，item 21）
- 设计依据：owner 批准 2026-11-25 的 auto 模式设计稿 v1.3（~/.orca/bots/bot-2/handoffs/auto-mode-design-draft-v1.md），原文拷入 docs/design/auto-mode.md（不改内容，头部加批准标注）。
- 三件套更新：plan.md 增 M6 里程碑节（M6-A=M6-1/2/3、M6-B=M6-4/5、M6-C=M6-6/7/8、M6-9 校准期，每块过决策节点 2）；checklist.yaml 追加 M6-A-0..3（只追加）。
- 本块范围：M6-1 plans 表（migration 7 + agentvault plans CLI）、M6-2 internal/auto 骨架（三入口别名 + 判档规则 v1 表驱动 + usage decision 字段落库）；M6-3 配额感知属后续，本块 auto 只做 GLM 档内选型。
- 红线复述：钥匙不落盘不进日志；不新增第三方依赖；migration 只追加；显式别名直通行为回归不变；:8788 冒烟不碰 :8787 生产；PR 不自合。

## [2026-11-25T18:40:00+08:00] evidence: M6-A 完成（M6-1 plans 表 + M6-2 internal/auto 骨架，PR #9）
- M6-1：provider migration 7（只追加）plans 表 provider/plan_tier/window_type/limit_value/remaining/refreshed_at/verified_at，主键三元组；SetPlan upsert / ListPlans / GetPlan(ErrNotFound)；CLI `agentvault plans set|list`（--used-pct 换算、verified>30 天标 verify 提醒）。TestPlanLifecycle 覆盖 upsert/多窗口/NotFound。
- M6-2：internal/auto 独立包——三入口 auto/auto-deep/auto-bg（不建 models 行、candidates() 拒绝、known() 专门分支 true、/v1/models 展示层追加 owned_by=agentvault）；判档规则 v1 表驱动 DefaultRules（thinking-on > alias-haiku > tools-present > small-max-tokens > no-tools > default，全部归 routine 兜底），deep 不降档由优先序构造保证并有单测；ExtractFeatures 双 wire 提取 thinking（anthropic thinking.type=enabled / reasoning_effort≠none / reasoning.effort），不读 system；目标表数据驱动 deep→glm-5.4（长上下文阈值 180k tokens 走 DeepLongContext，注释注明设计稿 [1m] 记法按脚注理解、目标暂同 glm-5.4）、routine/bg→glm-5.3-flash；pinned 入口跳判档但保留长上下文目标与观测。
- usage.Record 增 task_tier/matched_rule/decision_reason/via_manual 落库（usage 列幂等追加，无版本表），overflow/cache_rebind_cost/off_peak 留空位；forward/forwardResponses 全部 recordUsage 站点经 recordUsageCtx 统一打标，429 路径同样可审计；显式别名 matched_rule=explicit-alias、via_manual=true，其余字段零值。
- 验证：go test -count=1 ./... 10 包全绿（新增 auto 7 组单测、proxy 集成 4 例、provider/usage store 测试）；make lint（gofmt/vet/test）绿。
- Dev 冒烟：:8788 临时实例 + 本地 mock 上游——auto+thinking→glm-5.4、auto→glm-5.3-flash、auto-deep→glm-5.4、auto-bg（带 thinking 仍钉 bg）→glm-5.3-flash、显式 glm-5.4 直通原名；usage JSON 五条 task_tier/matched_rule/via_manual 全对；:8787 生产全程未触碰、未 make deploy。冒烟用一次性假 key，验证后已 `security delete-generic-password` 删除（复核 dump-keychain 无残留）。
- PR：draft https://github.com/zhezhe-star/AgentVault/pull/9 （标题注明 M6-A），不合并、不部署，继续盯 checks/review。
- 待后续块：M6-3 配额感知（隐藏接口客户端 + glm-quota.json 兜底 + 推断）、M6-6 owner 决策通道（NeedsOverflow 恒 false 至其落地）；M6-B/M6-C 块边界见 plan.md M6 节。

## [2026-11-25T18:55:00+08:00] evidence: PR #9 CI 修复后全绿
- 首轮 CI 仅 proxy 包两个新测试失败：usage sink 在响应流完整回写后才落记录，客户端先行断言拿到滞后/空记录（auto_test 索引 -1 panic + 字段滞后）。修复：usageRecorder 加锁 + last(t, n) 带 2s deadline 轮询（沿用 M5 消息测试同类教训）。本地 -count=2 与 -race 全绿后推送，CI check test 通过（run 45595643190）。
- PR 现状：draft、CI pass、无 review 意见；不合并不部署，继续盯 review。

## [2026-11-25T19:05:00+08:00] evidence: M6-A 补充完成——glm-5.4[1m] 修正 + M6-3 配额感知（PR #9）
- 修正（owner 反馈 item 1）：glm-5.4[1m] 不是脚注记法，是 /v1/models 真实别名（glm-5.4 的 1M 上下文变体；glm-5.3-flash 上下文超约 20 万 tokens 报 Prompt is too long）。目标表改为：deep/routine 档估算上下文 ≥200k tokens（Targets.LongContextTokens 可配，0=禁用）→ glm-5.4[1m]（LongContextTarget），bg 档不迁移；18:40 条目中「180k/DeepLongContext/按脚注理解」作废。
- M6-3 GLM 配额：internal/auto/quota.go——GLMQuotaClient GET open.bigmodel.cn/api/monitor/usage/quota/limit，Authorization 头直接放套餐 key（serve 从 provider store 取首把 active key，经 cfg.Secret.Get(cfg.Service, provider/keyID) 进程内读取，同 proxy keycache 通道；不落盘不进日志）；容错解析扁平与 {"data":…} 包装、0–1 分数、next_reset_time(unix-ms)；QuotaPoller 5 分钟轮询、失败指数退避翻倍上限 8x，API 失败自动降级 ~/.config/llm-schedule/glm-quota.json（unit=5→5h 窗、unit=6→weekly 周额度、unit=3 跳过），降级成功即视为恢复退避重置；Apply 灌 plans 表（window 5h/weekly，limit=100，remaining=100-pct，refreshed_at=next reset）。
- M6-3 开关与注入：serve --quota-poll（默认开，daemon re-exec 透传；真机冒烟必须关）；--quota-provider（默认 bigmodel）/--deepseek-provider（默认 deepseek）。proxy Server 增 SetQuotaSource（serve 装 PlanUsedPct——只读本地 plans 表取最紧 percentage，空表/错误=-1 即 unknown）与 SetDeepSeekStatus；forward/forwardResponses 在 resolveAuto 后 annotateQuota——软分档 <70 healthy / 70–95 elevated / >95 critical 只追加 decision_reason（"quota-elevated (88% used)"），不改 GLM 选型目标（溢出与 owner 确认通道属 M6-C）。
- DeepSeek 状态位：DeepSeekClient.IsAvailable GET api.deepseek.com/user/balance（Bearer 鉴权）解析 is_available；serve 起 goroutine 按 5 分钟周期探测缓存（deepSeekHolder 互斥锁），/admin/routing 透出 deepseek_available（未探测到省略）。
- 测试（全 httptest 假服务器，绝不触真实端点）：internal/auto/quota_test.go 10 组——fetch（扁平/data 包装/0-1 分数/Authorization 透传/非 200 报错触发降级）、LoadQuotaFile（unit 5/6 保留 3 跳过/缺文件报错）、QuotaPoller（API 失败降级文件且不 fail/成功直灌 source=api/nil client 纯文件模式）、QuotaBand 边界（-1/0/69.9/70/95/95.1/100）、AnnotateQuota（unknown 不注/88% 注 elevated/不改目标）、长上下文（auto+thinking 与 pinned-deep 超阈→[1m]、routine 超阈→[1m]、bg 超阈不动、正常 routine 不动、阈值可配/0 禁用）、DeepSeek（true/Bearer 头/CheckedAt/非 200 报错）。
- 验证：go build ./... + go vet 干净；go test -count=1 ./... 10 包绿、-count=2 auto 绿、go test -race ./... 全绿；make lint（fmt/vet/test）绿。
- Dev 冒烟：:8788 起 bin/agentvault serve --quota-poll=false——/v1/models 三入口展示正常、/admin/routing 正常、lsof 复核进程零对外连接（红线：不对 open.bigmodel.cn/api.deepseek.com 发真实请求）；plans set bigmodel --used-pct 42 + plans list 灌数/展示验证；沙箱 HOME 一次性目录，用后删除；:8787 未触碰、未 make deploy。
- PR：待本条提交推送后 `gh pr ready 9` 并更新标题/描述（M6-A 范围+证据），不合并不部署。

## [2026-11-27T19:40:00+08:00] evidence: M6-B 完成（M6-4 缓存亲和 + M6-5 router 五项改造，PR #10）
- M6-4 缓存亲和（internal/proxy/affinity.go 新增）：SessionID 头优先链 x-claude-code-session-id > x-parent-session-id（父优先于子）> x-session-id > session-id，值须 ^[\w-]{8,}$ 否则跳级；sessionAffinity 进程内 map（providerID/keyID/model/expiresAt），DefaultAffinityTTL=2h，serve --affinity-ttl 可配且 daemon re-exec 透传（0 复位默认）；lookup 过期即删 + router.bindingHealthy（model 仍被服务且 key 不冷却，锁内快照）不健康即删；bind 每请求刷新 TTL。粘性落 Decide 尾部（auto.Request 增 BoundModel）：绑定且健康 → TargetModel 强制回绑定模型（reason "sticky session kept …"，cache_rebind_cost=0）；目标不同则记重绑代价 contextTokens=ContextChars/4 → Decision.CacheRebind → usage cache_rebind_cost，matched_rule 追加 /rebind；能换 key 不换 provider = router.acquirePreferred（绑定 provider 候选排前、其余 provider 轮询兜底），forward/forwardResponses 均改走。
- M6-5 router：① cooldownState(model) 锁内快照（allCooling/soonest/breaker）；② candidate 增 upstream（该 provider 自己注册的别名 upstream id），upstreamName 前置改写废除，改写移到 pick 后逐 candidate（route.upstream != req.Model 才 rewriteModelField），一条别名多 provider 不同 upstream 不再 first-match 撞车；③ auto 重判：NoCandidate 且 !known 语义不变，all-cooling 时 autoRoute.onNoCandidate 一次性 ReDecide（deep/bg 恒 false；routine 备选 [Routine, LongContextTarget] 跳过空/不可用/当前；matched_rule 追加 /redecide）→ 原地改写 *Decision 与 body → continue 重 acquire；④ gate 不旁路：acquirePreferred 全程复用同一 gate tryAcquire/FIFO；⑤ M6-A 已达成，复核通过。
- 回归先行：TestAliasRewritePerCandidate 先写（一条别名在 mockprov 与 secondprov 注册不同 upstream，旧前置改写下 secondprov 请求会带上 mockprov 的 upstream id，新实现逐 candidate 改写正确，两 upstream 均被观察到且零漏改）。
- 测试：affinity_test.go 7 组（头优先级含 <8 字/垃圾值跳级、TTL 时钟注入过期即删、健康失效含冷却与 key 缺失、provider 偏好 4 连中、端到端同会话绑定稳定、重绑代价落库含 reason/tier/绑定保持）；auto_test.go 增 TestDecideSticky（同模型 sticky 注记/异模型 bound 胜出代价=1000/无绑定不动）与 TestReDecide（deep false/bg false/routine flash→[1m] 含 /redecide、[1m]→base 回落）；router_m6b_test.go 4 组（见 checklist M6-B-2；其中重判夹具把 glm-5.3-flash 隔离在独立 provider 冷却，避免共享 key 连坐冷却；gate 夹具 SetConcurrency=1 上游占位验证 auto 排队）。
- 验证：go test -count=1 ./... 10 包全绿；-count=2 proxy+auto 绿；go test -race ./... 全绿；make lint（fmt/vet/test）绿。
- Dev 冒烟（:8788，--quota-poll=false）：沙箱 AGENTVAULT_HOME + mock 上游 127.0.0.1:18790——①显式 glm-5.4 → 200 matched_rule=explicit-alias via_manual=1；②auto+X-Claude-Code-Session-Id → 绑定 glm-5.3-flash（small-max-tokens）；③同会话第二请求 → "sticky session kept glm-5.3-flash"；④同会话 thinking 请求 → task_tier=deep matched_rule=thinking-on/rebind decision_reason "cache rebind from glm-5.3-flash (est. 8 cached tokens lost)" cache_rebind_cost=8 落库；lsof 复核进程仅有 127.0.0.1:8788 LISTEN 零对外连接。:8787 生产（pid 21604）未触碰、未 make deploy。
- 冒烟清理：假 key `security delete-generic-password` 已删（复核无残留）；沙箱 /tmp/av-m6b-smoke 与 mock 进程已清。排障备注：go-keyring v0.2.8 Set 走 `security -i` 子进程，HOME 指向沙箱时 security 解析默认钥匙串挂死——沙箱一律用 AGENTVAULT_HOME 而非 HOME 覆盖（已记入本条备查）。
- PR：https://github.com/zhezhe-star/AgentVault/pull/10（标题注明 M6-B），不合并不部署，继续盯 checks/review。

## [2026-11-28T10:55:00+08:00] evidence: M6-C 完成（M6-6 owner 决策通道 + M6-7 错峰窗口 + M6-8 观测面，PR #11）
- M6-6 决策通道：migration 8 追加 pending_decision 表（只追加，含 idx_pending_status）；internal/provider/pending.go CRUD 全套（HasOpenPending 按 tier/provider/model 类去重；DecidePending 仅从 pending 态，重复决 = ErrNotFound；DecideAllPending 批量；CountOpenPending 面板用）。proxy resolveOverflow：软档门（auto.OverflowEligible：elevated 仅 background、critical bg+routine、deep 恒 false）→ deepSeekUsable（vault 行 + active key + probe !Available 反证）门控 → 去重 → 落库（EstTokens=ContextChars/4，EstCost=tokens/1e6×0.27 展示位）→ 事件文件（internal/auto/events.go，JSONL O_APPEND 0600，字段仅 ts/type/id/task_tier/provider/model/decision/est_tokens/est_cost/reason，零 key/body）。e239 落地：请求本体永不溢出（NeedsOverflow 仅标注），pending 未决请求照常 GLM；deepseek 无行/探活不可用降级 reason "overflow candidate suppressed: deepseek unavailable"。CLI auto pending/approve <id|all>/deny <id>（决策事件同写事件文件）；Console /console/api/pending GET+POST（{"decision":"approve"|"deny","id":N|"all"}）+ static 卡片批准/拒绝按钮；PendingDecision 加 json snake_case 标签供 console 序列化。
- M6-7 错峰：internal/auto/offpeak.go——Window（StartHour/EndHour/Weekdays），Start>End 跨午夜，Start==End 解析期拒绝（fail-safe 方向钉死标准档）；PeakWindows.InPeak/IsOffPeak（空表恒 peak）；offPeakSpec{hours_utc,weekdays,weekday_timezone} LiteLLM 风格；LoadOffPeakConfig 缺文件=内置默认（GLM 周一至五 14-18 UTC+8、DeepSeek 周一至五 9-12+14-18 UTC+8，周末皆闲时）、坏文件=错误由 serve 降级空窗口。off_peak 落 usage（M6-A 预留列启用，recordUsageCtx 透传 decision.OffPeak）。闲时放宽：router.offPeakBoost 钩子 effectiveLimit per-pick 求值（窗口开合不动 gate），serve 装 --offpeak-concurrency-factor（默认 1.5，RunE 校验 >=1），仅 QuotaProvider（GLM）且 GLMOffPeak 时 ×factor，limit<=0 恒 0。
- M6-8 观测面：autoRoute.stampHeaders 于 WriteHeader 前——x-agentvault-route（providerID/model，含显式别名回归不变）、x-agentvault-decision（tier:rule，auto only）、x-agentvault-off-peak（入口 only）；/admin/routing 增 auto{requests{tier},overflow_candidates,pending}。
- serve 面：--events-path/--offpeak-config/--offpeak-concurrency-factor 三旗 + serveOptions/execArgs daemon 透传；SetDeepSeekProvider 接既有 --deepseek-provider；坏 offpeak 配置启动不失败（降级空窗 + 闲时关闭）。
- 测试：offpeak_test.go 8 组（跨午夜边界逐时/9-9 parse 拒绝/weekday 选中/IANA 换算 06:30UTC=14:30 上海含 13:59/18:01 边界/错误族/空表恒 peak/默认窗含周末闲时/Load 三态）；pending_test.go 2 组（全链路生命周期 + 去重四分类/决后释放）；auto_m6c_test.go 6 组（filing 全链含事件文件与禁含 key/body/去重/决后类释放/deep 永不 + 档位资格 4 子组 + 三头与显式别名仅 route + off_peak usage 落库 + admin 面板数断言 + console API GET/deny/400 + boost effectiveLimit 4 断言）；auto_test.go（CLI）TestCLIAutoDecisionFlow。排障备注：seedPending 未先 t.Setenv 会写进真实 ~/.config —— 已修并将误写一行 sqlite DELETE 清除（复核 COUNT=0）。
- 验证：go test -count=1 ./... 全绿；-count=2 proxy+auto+provider+console 绿；go test -race ./... 全绿；make lint（fmt/vet/test）绿。
- Dev 冒烟（:8788，--quota-poll=false，沙箱 AGENTVAULT_HOME=/tmp/m6c-smoke + 复用 127.0.0.1:18790 mock 上游）：①显式 test-model → 200 仅 X-Agentvault-Route: mockprov/test-model；②plans set --used-pct 96 灌档，auto-bg → decision_reason "…quota-critical (96% used); overflow candidate suppressed: deepseek unavailable"、off_peak=true（周五 10:55 在 GLM 14-18 窗外）、无 pending（§7 降级正确）；③补 deepseek 假 provider 行后同请求 → 头 "background:pinned-bg/overflow-candidate"、事件文件 1 行 pending_decision_created、CLI auto pending 展示 #1（est 7 tok）、usage overflow=false（本体未溢出，e239）；④/admin/routing auto={background:4,overflow_candidates:1,pending:1}；⑤console/api/pending GET 列表 → POST deny id=1 → CLI pending 空 → 再 filing → auto approve all → 空；⑥lsof 复核进程仅 127.0.0.1:8788 LISTEN 零对外连接。:8787 生产（pid 14169）未触碰、未 make deploy。
- 冒烟清理：假 key mockprov/k1、deepseek/ds1 已 security delete-generic-password（find 复核均 not found）；沙箱 /tmp/m6c-smoke 已删。排障备注：memory secret 后端不跨 daemon re-exec 进程，冒烟须用钥匙串（AGENTVAULT_HOME 沙箱 + 真 HOME，勿覆盖 HOME——security -i 挂死旧坑）；add-key 须在 add-model 之前（add-model 自动建 key 行致 UNIQUE 冲突）。
- PR：待本条提交推送后建 PR #11（标题注明 M6-C），不合并不部署。

## [2026-12-02T01:12:00+08:00] evidence: 生产代理从停止状态恢复（make deploy）
- 发现：服务已停，`~/.config/agentvault/proxy.pid` 残留 pid 45766（`status` 显示 running=false），8787/8788 均无 LISTEN，无 launchd 守护；代码侧 git 工作区干净、HEAD=origin/main（合并 PR #13），DB WAL 最后写入 12-01 22:34。
- 启动流程（用户确认后，在 main 主 checkout）：复核分支 → `make deploy`（build → stop 残留 pid → 轮询确认 :8787 空闲 → `serve --addr 127.0.0.1:8787 --daemon` → 轮询确认监听 → status）→ 新 pid 95154。
- 验证：跨 Bash 命令 `agentvault status` 仍 running=true；lsof 显示 agentvault 95154 仅 `127.0.0.1:8787` LISTEN；`/`、`/v1/models`、`/admin/routing` 均 HTTP 200；bigmodel 2 active keys/30 models、deepseek 1 key/1 model，冷却与熔断 key 均 0。
- 文档：README.md 第 3 节补充生产重启流程（make deploy 七步）与启动后独立复核命令，并修正部署纪律条目的 `:8787` 排版。

## [2026-12-02T10:08:00+08:00] evidence: stale pid 导致 make deploy 失败，清理后恢复
- 发现：`status` 显示 pid 43365 running=false、8787 无 LISTEN，但 `proxy.pid` 仍残留 43365；`kill -0 43365` 确认进程早已不存在。
- 故障现象：直接 `make deploy` 失败——`serve --daemon` 报 `proxy already running (pid 43365)`；Makefile 内置的 `agentvault stop` 在进程已不存在时只打印 `proxy not running` 而未清除 stale pid 文件，导致部署卡在自带的安全守卫上。
- 处理：手动 `./bin/agentvault stop` 清掉 `~/.config/agentvault/proxy.pid` → 重跑 `make deploy` 成功，新 pid 45219。
- 验证：跨命令 `status` running=true；lsof 显示 agentvault 45219 仅 `127.0.0.1:8787` LISTEN；`/`、`/v1/models`、`/admin/routing` 均 HTTP 200；bigmodel 2 active keys/30 models、deepseek 1 key/1 model，冷却与熔断 key 均 0。
- 文档：README.md 第 3 节增补 stale pid 排障段（先 `agentvault stop` 清理再 `make deploy`）。

## [2026-12-03T09:56:00+08:00] evidence: 报告「又断掉」——实为服务健康，未重启；修正过时文档
- 用户反馈应用又断。核查：pid 45219 自 12-02 10:07 起未变、running=true、8787 LISTEN、三个端点 200；真实模型 glm-5.3-flash 短请求转发返回 200；系统日志无 crash/killed 记录；`/admin/routing` 全绿（cooling/breaker 0，deepseek_available=true，周配额余 23%、5h 余 99%）。结论：proxy 未断，无需重启。
- 使用记录停在 08:10:30，近 24h 有 23 条 429、3 条 502（glm-5.4 大上下文 300s+ 超时）；08:04:48 一条 429 后 08:05 即恢复 200。推测客户端侧断连/停 requests 或被上游限流，非 proxy 进程故障。
- 重要发现：代码 HEAD 已是 PR #14（76b67c9，zero-downtime deploy），`bin/agentvault` 10:07 构建已含 `handoff ok, draining old`/rollback 特性，`Makefile` 也已改为 `agentvault deploy`。但 12-02 写的 README 第 3 节仍描述旧版 stop→start 七步与 stale pid 手动清理排障——已过时且不准确。
- 文档修正：README 第 3 节 `make deploy` 步骤改为 PR #14 无损热切换（SO_REUSEPORT 并行绑定→探活→排空旧进程→失败回滚 prev-bin）；排障段改为「先判定是否真断」的探活命令序列，并说明无 launchd 守护、429/502 需查 usage_records。
- 未对运行中的生产实例做任何重启/停止操作。

## [2026-12-03T10:02:00+08:00] evidence: 新增 launchd 崩溃自愈守护（用户授权）
- 用户同意加守护服务。方案：用户级 LaunchAgent `~/Library/LaunchAgents/com.agentvault.watchdog.plist`（RunAtLoad + StartInterval=30），执行 `scripts/watchdog.sh` 只探 `/healthz`；健康零动作，确认 pid 不存活才清 stale pid 并 `serve --daemon` 拉起，日志 `~/.config/agentvault/watchdog.log`。
- 设计取舍：不用 KeepAlive 直接托管 server——`make deploy` 热切换会在旧实例仍监听时起新实例并被 deploy 回收旧 pid，被 launchd 接管的进程会在 deploy 期间复活争抢端口；守护脚本只在真 down 时介入，避开该窗口。用户级 Agent（非 Daemon）必须为访问 Keychain 中的 key。
- 加载：`plutil -lint` OK → `launchctl bootstrap gui/$(id -u)` 成功，run interval=30s。健康路径实跑无日志污染。
- 故障演练：`agentvault stop` 停掉 pid 45219 → 下一轮守护约 24s 后自动拉起新 pid 15667，healthz=200，真实 glm-5.3-flash 请求 200。验证成功。
- 文档：README 新增 3.1 节（守护机制、维护命令、用户级 Agent 原因）；run-log 本条。守护脚本与 plist 为新增文件，连同 README/run-log 均未提交。


## [2026-12-15T00:25:00+08:00] review: auto 模式两周校准复盘（M6-9，item 29）
- 数据：`usage --json` 全量 19,647 条（11-28T19:01Z→12-14）+ pending_decision 表 + events 文件。报告全文见 item 29 评论（/tmp/av-calibration-report.md）。
- 结论：路由规则无需调参；档位 deep 1,633/routine 162/bg 2；sticky 1,618/1,633；overflow=0；429 递减（36→2/日）；周配额峰值 79%→周五清零→46%，与设计吻合。auto-bg 降档不做（bg 两周 2 条）。
- 发现：①[1m] 重绑 ping-pong——12-07 07:13–08:38 同一会话 53 次重绑、估计丢 13.5M cached tokens（亲和未写回 [1m] 变体，建议修）；②watchdog.sh 救援只带 --addr，会丢 auto 全套启动参数（降级风险）；③proxy.pid 缺失致 status 显示 running=false 而进程健康（观测误导）；④pending #2（12-03 bg 候选 74 tokens）挂 12 天待 owner 处理。
- 口径备注：tokens_in 仅计非缓存输入（extract.go 不含 cache_read/creation），真实配额以上游轮询为准。
- 待办：修复 PR（①+③，顺带统一 watchdog 启动参数）待 owner 批准后由 worker 开做；本条目随该 PR 落库。本条为追记，主 checkout 尚有 12-03 watchdog 工作未提交的改动（README/run-log/scripts），提交时注意分开。

## [2026-12-16T10:28:00+08:00] decision: M6-9 修复 PR 根因核实与修法（[1m] 重绑 / proxy.pid 缺失 / watchdog 丢参）
- 根因核实（代码 + 生产库只读查询 `sqlite3 -readonly`，不触 :8787 进程）：①`auto.Decide` 尾部亲和块只要「绑定模型 ≠ 新选目标」就用绑定模型覆盖 TargetModel，长上下文重判（≥200k → glm-5.4[1m]）被亲和压掉；usage_records 里 12-07 07:13–08:38Z 的 53 条 `/rebind` 记录 **model 全是 glm-5.4**、status 全 200、cache_rebind_cost 合计 13,511,764——即每次都没真正换模型，却按全上下文计了代价。生产 models 表里 `glm-5.4[1m]` 的 upstream 同为 `glm-5.4`，所以 13.5M 是决策层估算而非实测丢失。同根因还会让绑定 flash 的 routine 会话溢出后仍发 flash（flash 拒 >200k）。②proxy.pid 缺失：pid 文件是每数据目录一个的共享槽位、无所有权——runProxy 无条件覆盖、退出时只要文件写着自己就删，stop 发信号后无条件删，status/deploy 只信文件。目录 mtime 12-07 17:48 为最后一次条目变更，具体删除路径无法还原（候选：同数据目录的临时前台 serve 退出清理、stop 竞态）。后果不止观测：status 误报 running=false，`make deploy` 会按「无旧实例」在 69142 旁起新实例（SO_REUSEPORT）且永不排空旧进程。③watchdog.sh 救援只带 `--addr`，丢 `--quota-poll/--affinity-ttl/--events-path/--offpeak-*`（当前值恰为默认值故暂未降级，但与 Makefile deploy 两处维护必漂移）。
- 修法：长上下文重判是能力约束、压过亲和——溢出恰好一次计价 rebind，proxy `onBind` 把 [1m] 写回亲和，会话后续 sticky；`/rebind` 与 cache_rebind_cost 只记「真的换离绑定模型」的决策，保持绑定模型（跳过重选）改记 `sticky session kept X (fresh pick Y skipped)`、代价 0（原把「没换」也记成 rebind，正是 12-07 风暴被读成丢缓存的来源）。取舍：会话绑定 [1m] 后上下文回落也不回切 glm-5.4（回切白丢缓存，保留安全默认）；未注册 `glm-5.4[1m]` 别名的环境里溢出请求会 404（与未绑定会话现状一致）。
- pid 文件：引入所有权规则（槽位空闲 / 记录进程已亡 / 记录即自己 / deploy `--takeover` 接棒 才写；退出时仅文件仍写着自己才删）；`serve --daemon` 对 stale pid 直接替换；stop 仅删仍指向被停进程的记录；status 记录缺失时探 /healthz、认领端口上唯一的 proxy 监听进程（lsof -F pc + 命令名含 agentvault）并补写 pid 文件；deploy 无可用记录时认领未记录监听、新实例 listening 后排空（多个全排）。测试夹具通过 ListenerPIDs 钩子注入，**永不对真实端口 lsof/发信号**。
- 启动参数单一来源：`scripts/serve.args`（一行一个 argv、`''` 空串、`$HOME` 展开）供 `make deploy`（`agentvault deploy --serve-args`，回滚实例同参）与 watchdog 救援（`scripts/serve-args.sh`，bash 3.2 兼容）共用；Go/bash 读取器由 parity 测试守住。
- 落库纪律：12-03 watchdog 工作与 12-15 复盘条目按主 checkout 原文分两笔提交（a8ba04d / 9d10766），改动在其后；主 checkout 只读未动。
- 附带：PR #14 的 `TestReusePortHandoverNoRefusal` 在本机负载下 6 跑 2–4 挂（基线 76b67c9 同样挂），诊断为 macOS accept backlog（somaxconn=128）溢出即 RST——对单个普通 listener 同样复现，与 REUSEPORT 无关；且 macOS 上新连接全去最新绑定的 listener，旧服务器一条都没服务到。改为有界并发 + 预置一条旧服务器在途请求 + 全部被 handler 接收后再 Shutdown，负载下 40/40 绿（79742df）。

## [2026-12-16T10:36:00+08:00] evidence: M6-9 修复实现与验证（回归测试 / 沙箱冒烟 / lint 全绿）
- [1m] 回归：internal/auto `TestDecideLongContextOutranksAffinity`（搬一次→后续 sticky→回落保 [1m]→routine 脱 flash→bg 不迁→未绑定）+ `TestDecideSticky` 改写；internal/proxy `TestLongContextRebindWritesBackAffinity`（经转发 loop 端到端：第 1 请求落 [1m] 且 /long-context+/rebind、代价≥阈值、亲和写回；第 2–4 请求 sticky 零代价、matched_rule=pinned-deep/long-context；上下文回落后仍保 [1m] 并记 `fresh pick glm-5.4 skipped`）+ `TestLongContextOverrideBeatsFlashBinding`；`TestAffinityRebindCostRecorded` 改为 `TestAffinityStickyOverFreshPick`。**四组在旧 Decide（git show HEAD:internal/auto/auto.go）下全红、修复后全绿**。
- pid/status/deploy：cmd/agentvault `serve_test.go` 7 组（pid 原子写读回 0600 无 tmp 残留 / ownsPidFile 五例含「在线 daemon 已记录则临时 serve 不得认领」/ removePidIf 只删自己的 / stop 端到端停掉替身进程并清记录 + 第二次 stop 清 stale / status 对进程内 httptest 监听（lsof 报 agentvault.test）认领并补写 pid 文件、再查走正常路径 / 无监听时 running=false 且不造记录 / --takeover 透传 daemon re-exec 且 12-03 全套参数齐）；internal/deploy 认领 4 组（pid 文件缺失 / 记录 stale / 多个未记录监听全排 / 认领后绑定失败走 stop→start）+ `LoadServeArgs`/`ServeAddr` + `TestServeArgsBashParity`（Go 与 /bin/bash 3.2 读同一 serve.args 逐 token 相等，且含 12-03 生产进程全部参数）+ Makefile deploy body 断言 `--serve-args $(SERVE_ARGS)` 与 watchdog 不再 `serve --addr "$ADDR" --daemon`。
- 沙箱冒烟（:18787/:18788，一次性 AGENTVAULT_HOME=/tmp/m69-smoke，memory 后端，`--quota-poll=false`，零外联）：A `serve --daemon` pid 文件=daemon pid、status running=true、ps 命令行含全套参数；B 删 pid 文件 → status 打印 `adopted live listener pid N`、running=true、pid 文件补回=N；C 同数据目录另起端口的前台 serve 退出后 pid 文件仍=N、daemon 健康；D 再删 pid 文件 → `deploy --serve-args` 调试日志 `read old pid=0 → unrecorded listeners=[N] → handoff started → handoff ok, draining old`，新 pid 写回、旧 N 已排空；E `stop` 后跑 watchdog（AGENTVAULT_BIN/AGENTVAULT_SERVE_ARGS/AGENTVAULT_HOME 覆盖）→ 拉起的进程命令行含 --quota-poll/--affinity-ttl/--events-path/--offpeak-concurrency-factor，watchdog.log 记录实际参数；F 18787/18788 无残留监听、沙箱已删。
- 验证：`make lint`（gofmt/vet/go test ./...）全绿 11 包；`go test -race ./...` 绿；proxy+auto `-count=2` 绿；负载下 handover 测试 40/40。
- 红线复核：生产 :8787（pid 69142，12-03 16:59 起）未触碰、未 make deploy、生产 pid 文件状态未变（仍缺失，部署前见 PR 说明）；主 checkout 未写入；无新增第三方依赖；无 DB 迁移；测试与冒烟仅 httptest/回环假上游。

## [2026-12-16T10:44:00+08:00] publish: M6-9 修复 PR #16 开出，CI 绿（不合并不部署）
- PR：https://github.com/zhezhe-star/AgentVault/pull/16（base main，分支 zhezhe-star/m6-9-fix）。提交序列：a8ba04d 落库 12-03 watchdog 工作（原文）→ 9d10766 落库 12-15 复盘条目（原文）→ e82224f [1m] 修复 → d46bb78 pid/status/deploy + serve.args 单一来源 → 79742df handover 测试去抖 → 8653ae9 README/三件套 → 1d7de9b status 诊断提示 → ffcd420 quota 测试去竞态。
- CI 首跑红：`TestQuotaPerKeyExhausted` "call 3 status = 200, want 429"。核查 main 最近六次 CI 全红且同一断言（PR #13 12-01 合并起），与本 PR 改动无关——usage 记录在响应流回之后才落库，测试在上一条记录落库前就断言下一次 429。修法：三个 quota 测试在每次被接受的调用后等待记录落库（`awaitRecordedTokens`）再发下一次；配额执行语义不变（ffcd420）。复跑 CI 绿（run 49703778108，test job SUCCESS，52s）。
- 推送直连：全局 http.proxy=127.0.0.1:7897 停机，`git -c http.proxy= -c https.proxy= push` 可用；gh 走 `HTTPS_PROXY=` 同理。
- 待协调者：合并批准后从 main 主 checkout `make deploy`。生产 pid 文件仍缺失，deploy 会认领 69142 为旧实例并在新实例 listening 后排空；或先跑一次 `./bin/agentvault status` 让新 status 把 pid 文件补回。

## [2026-12-18T09:35:00+08:00] decision: 热切换时旧实例等在途请求做完再退出 — 根因复现与修法（item 73）
- 背景：12-17 沙箱实测（生产二进制副本当旧实例、备用端口、真实流式请求）——空闲切换 254 次探测全 200；有在途请求时，一条流式回答数到 433/2500 在 deploy 瞬间被切断，客户端收不到结束事件。owner 硬要求：网关运行中不能重启、不能因报错中断任务。上轮本条工作被模型 429 打断（分支停在 main e5d9486、无提交），12-18 09:30 续做。
- 根因复现（main e5d9486 未改代码，`internal/proxy` 临时测试：test binary re-exec 成子进程跑真实 `ListenAndServe`，父进程发流式请求、读到首分片 `data: {"i":0}` 后 `kill -TERM`）：`stream ended 3ms after SIGTERM with read error: unexpected EOF`、`child exited 3ms after SIGTERM`、子进程 stderr `ListenAndServe returned nil=true after 11ms`、`chunks received: 1 of 20 (+ [DONE])`。代码走读与之一致：`ListenAndServe` 在子协程里调 `srv.Shutdown(5s)`，`srv.Serve(ln)` 在监听器关闭后立刻返回 `ErrServerClosed`，函数随之返回 → `runProxy` 返回 → 进程退出，那 5 秒没人等；且 5 秒对 LLM 流式回答本身也太短。
- 修法：`ListenAndServe` 拆成 bind + `serve(ctx, ln)`；`serve` 在 `ctx.Done()` 后调 `drain`：先打一行「closing listener; N request(s) in flight; waiting up to X」，再**同步**等 `srv.Shutdown(ctx)` 返回——`Shutdown` 关监听器后轮询到所有连接 idle（所有 handler 返回）才返回；排队中的请求所在连接同样 active，故转发中与 FIFO 排队中都在等待范围。上限 `--shutdown-timeout` → `proxy.DefaultShutdownTimeout`，默认 **15m**：一条请求最多在队列里等 `--queue-timeout`（生产 2m），再最多等上游客户端超时（`http.Client.Timeout` 10m），最坏 12m 之上留余量（任务建议 ≥10m）。到期 `DeadlineExceeded` → 打「timed out … N request(s) still in flight; exiting cuts them」后退出；排空期间第二发 `SIGTERM`/`SIGINT` → 打「aborted by a second signal」并返回 `ErrDrainAborted`（逃生口，不用 SIGKILL）。日志走 `log.Printf` 到 stderr，只含计数与时长。
- deploy 对齐：`DefaultDrainTimeout = proxy.DefaultShutdownTimeout + DrainSlack(1m) = 16m`（原 15s），`DrainBudget(x)` 在 serve args 显式 `--shutdown-timeout x` 更大时抬到 `x+1m`；`drainOld` 改为打 signalled / exited after X / 每 30s 仍在排空 / 预算耗尽才 `SIGKILL`（WARNING，仅兜底），返回值不变（deploy 成败看新实例）。
- pid 记录：`runProxy` 在排空开始（ctx.Done）与退出时各释放一次（`removePidIf` 自己才删）。记录标记「在服务的实例」；否则 deploy 回退 stop→start 的 `StartNew(false)`、回滚 `startDaemon`、watchdog 救援的 `spawnDaemon` 会被排空中的旧进程以 `proxy already running` 挡住整个排空期。
- daemon 日志：`spawnDaemon` 把子进程 stdout/stderr 接到 `<data-dir>/proxy.log`（0600 追加，打开失败回退丢弃）而非 `/dev/null`，否则排空三行与 panic 栈在生产根本看不见。
- 不改：`scripts/serve.args`（不写 `--shutdown-timeout`，默认生效；写进文件须等 prev 二进制也认识该 flag，deploy 会读它抬预算）、`scripts/watchdog.sh`、`serve stop` 的立即返回 + 清记录语义（只改提示语）。
- 新增正式测试对旧 `serve` 实现跑红（临时换回旧实现）：`TestSIGTERMLetsInFlightStreamFinish` "helper exited within 500ms of SIGTERM while its request was still streaming"、`TestSIGTERMLetsQueuedRequestRunToo` "stream cut after 1/10 chunks: unexpected EOF"、`TestSIGTERMDrainTimeoutExitsAtCap` "exited before its 500ms drain budget was spent"、`TestSecondSignalAbortsDrain` "exited after one SIGTERM despite a 1m budget"；恢复修复后四个全绿。

## [2026-12-18T09:55:00+08:00] evidence: 排空实现与验证（集成测试 / deploy 预算 / pid 记录 / :18787 沙箱演练 / lint 全绿）
- internal/proxy `drain_test.go`（`//go:build unix`）：子进程 = test binary 自身 re-exec（`TestDrainHelperProcess`，仅作子进程时运行），绑定 `127.0.0.1:0` 后把地址打到 stdout（无预选端口、无写死端口），上游 httptest 慢 SSE，secret 用内存后端。①`TestSIGTERMLetsInFlightStreamFinish`：首分片后 SIGTERM，500ms 后子进程仍活、新连接 `ECONNREFUSED`（本用例无第二监听者）、流完整收到 20 分片 + `[DONE]` + 干净 EOF、进程退出时间 ≥ 流结束时间且滞后 <3s、stderr 含 closing listener / complete 两行且不含测试 key；②`TestSIGTERMLetsQueuedRequestRunToo`：provider 并发上限 1，A 持槽、B 经 `/admin/routing queued=1` 确认在排队，SIGTERM 后 A、B 都完整完成（B 在 A 之后），进程在 B 结束后才退出，日志 `2 request(s) in flight`；③`TestSIGTERMDrainTimeoutExitsAtCap`：上限 500ms、流 20s——250ms 时仍活，退出时刻 ∈ [500ms, 500ms+3s]，流被切断，日志含 timed out；④`TestSecondSignalAbortsDrain`：1m 上限下第二发 SIGTERM 后 <3s 退出、流被切、`serve` 返回 `ErrDrainAborted`、日志含 aborted。稳定性：`-count=12` 与 `-count=4 -cpu 1,2` 全绿；`go test -race` proxy/cmd/deploy 绿。
- internal/deploy：`TestDrainBudgetCoversProxyShutdownTimeout`（默认 ≥ proxy 上限 + slack；proxy 上限 ≥10m 且 ≥ queue 2m + 10m；flag 缺省/等于默认/更大/远大四种 `DrainBudget`；提交的 serve.args 无 `--shutdown-timeout` 故走默认对）、`TestRunDrainWaitsForOldToFinish`（SIGTERM 后旧实例 5 次轮询才退出：deploy 等满、不 KILL、不回滚）、`TestRunDrainBudgetExhaustedSIGKILLLastResort`（卡死：等满预算后恰好一次 SIGKILL 且是最后一个事件）、`TestServeShutdownTimeoutFromArgs`（读 `--shutdown-timeout`，0s/-1m/abc 拒绝）。
- cmd/agentvault：`TestServeTakeoverFlagThroughDaemonReexec` 增断言 re-exec 带 `--shutdown-timeout 15m0s`（零值也给默认而非 `0s`）、显式 30m 透传且 `--takeover` 仍最后；`TestServeShutdownTimeoutFlagValidation`（0s/-5m 拒绝，flag 默认 = proxy 默认）；`serve_drain_test.go` `TestRunProxyReleasesPidRecordWhenDrainStarts`（进程内跑真实 `runProxy`，流式中途对自己发 SIGTERM：pid 记录 3s 内消失而 `runProxy` 未返回、流 21 行完整、随后返回 nil）。
- :18787 沙箱演练（`AGENTVAULT_HOME=/tmp/av-drain-smoke/home`、memory 后端零钥匙串、`--quota-poll=false` 零外联、沙箱 serve.args 同生产形状但地址 18787）：A 全新 `deploy --serve-args` 起旧实例，ps 命令行含 `--shutdown-timeout 15m0s`；B 慢请求在途（客户端 6s 滴灌请求体，handler 卡在 `io.ReadAll`）时再跑 `deploy`：切换 + 排空全程 healthz **60/60 个 200**，deploy 打 `old proxy [42547] signalled … (waiting up to 16m0s)` → `exited after 4.823s; its in-flight requests finished`，慢客户端收到完整 `HTTP/1.1 404`（model nope）而非重置，新 pid 成唯一监听者、旧 pid 消失，`proxy.log`（0600）含旧实例 `drain: closing listener; 1 request(s) in flight` → `complete after 4.759s`；C 空闲 `serve stop`：立即返回、pid 文件清空、0.3s 内进程退出；D 带 `--shutdown-timeout 20m0s` 的 serve.args 启动正常；E `serve stop` 后跑 watchdog（AGENTVAULT_BIN/SERVE_ARGS/HOME 覆盖）：救援拉起、命令行带 `--shutdown-timeout 15m0s` 全参、healthz 200；F 对 daemon `kill -STOP` 模拟卡死 → watchdog `healthz down but pid alive — treating as wedged` → TERM → 3s → KILL → 重新拉起 200（卡死路径不受新等待逻辑影响）。清理后 18787 零监听、沙箱已删。
- 验证：`make lint` 等价（gofmt 无输出、`go vet ./...`、`go test ./...`）11 包全绿。
- 红线复核：生产 :8787 未触碰、未 make deploy、未向 8787 进程发信号；`~/.config/agentvault/` 未写入（巡检时发现生产监听已是 pid 39219、09:45:55 从 main 重新部署——非本 worker 所为，watchdog.log 无新条目，疑为协调者部署；本条工作全程只读查看）；未碰 8789；测试与演练仅 httptest/回环假上游；无钥匙串访问；无新增依赖；无 DB 迁移；`scripts/serve.args` 未改。

## [2026-12-18T10:00:00+08:00] publish: 热切换无损排空 PR #17 开出，CI 绿（不合并不部署）
- PR：https://github.com/zhezhe-star/AgentVault/pull/17（base main，分支 zhezhe-star/hot-reload-drain-requests）。提交：25459a1 fix(proxy) serve 同步等 Shutdown、`--shutdown-timeout` 默认 15m、四组 helper 子进程集成测试 → c1b2c35 fix(deploy,serve) 预算 16m 由 proxy 常量推导 + serve args 覆盖、pid 记录排空开始即释放、daemon 日志落 proxy.log、`serve stop` 提示 → 08f6a92 docs（README §3/§3.1、plan M7 注记、checklist M7-1~3、run-log）。
- CI：run 50205440425 test job PASS（25s，ubuntu）；日志核对 Linux 上 TestSIGTERM* 四组、TestRunProxyReleasesPidRecordWhenDrainStarts、deploy 四组均实际执行通过（TestDrainHelperProcess 作为顶层用例按设计 SKIP）。
- 待协调者：合并批准后从 main 主 checkout `make deploy`。部署步骤不变；本次 deploy 排空的现网二进制（pid 39219，e5d9486）收到 TERM 立刻退出，下一次 deploy 起旧实例才真正等在途请求（`make deploy` 最长阻塞 15m，每 30s 打一行进度）；新增 `~/.config/agentvault/proxy.log`；要调 `--shutdown-timeout` 须等 prev 二进制认识该 flag 后再写进 serve.args。

## [2026-12-18T10:15:00+08:00] decision: deploy 默认不等待排空，--wait-drain 保留等待（item 73 协调者追加）
- 口径：owner 验收是「即使有正在进行中的任务，更新也要能完成；起新实例接流量，旧实例把在途请求做完」。按 PR #17 首版，`drainOld` 一直等到旧实例退出，`make deploy` 最长阻塞 16 分钟，后面的 `cp bin/agentvault bin/agentvault.prev` 和 `status` 都要等——不需要。
- 改法：`deploy.Options.WaitDrain`（CLI `--wait-drain`，默认 false）。默认路径：旧实例收到 SIGTERM 后，`awaitListenersClosed` 在探活预算（10s）内确认其监听器已关（SO_REUSEPORT 下残留的监听器会继续分走新连接；仍在则打 WARNING「still holds a LISTEN socket … inspect or kill it」），随即返回成功并打一行 `old proxy [pid] signalled: still draining in-flight requests in the background, exits on its own within 15m0s (its --shutdown-timeout); deploy is not waiting — pass --wait-drain to wait, or watch proxy.log`（上限取 serve args 的 `--shutdown-timeout`，缺省 proxy 默认）。`--wait-drain`：保留等待 + 每 30s 进度 + 预算耗尽才 SIGKILL（WARNING）。`DrainBudget` 只在 `--wait-drain` 时计算；默认路径的超时兜底由旧实例自己的 `--shutdown-timeout` 保证。`TestDrainBudgetCoversProxyShutdownTimeout` 保留。
- Makefile：deploy 目标不变（不带 `--wait-drain`），注释更新；`TestMakefileDeployOrder` 新增钉住「recipe 不含 --wait-drain」与「deploy → cp .prev → status 顺序」。
- `agentvault.prev` 在旧实例仍排空时被刷新有没有问题：没有。旧实例运行的是它启动时已打开的 `bin/agentvault` 旧 inode（`go build -o` 在 deploy 之前就用新文件替换了该路径，此前每次部署对在线实例都是如此）；`.prev` 是另一个文件，只会在下一次 deploy 失败回滚时作为新进程执行，与仍在排空的旧进程无关；`status` 读到的 pid 文件已是新实例。沙箱实测默认路径 deploy 0.06s 返回后立即 cp + status，旧实例仍活并在 4.8s 后做完慢请求退出。
- 残余：默认路径不会去杀一个 TERM 后仍持有监听器的卡死旧进程（只 WARNING）；需要自动兜底就用 `--wait-drain`（预算后 SIGKILL）。macOS 实测：对 SIGSTOP 中的 Go 进程发 TERM 再 CONT，该 TERM 会丢（最小 `signal.Notify(SIGTERM)` Go 程序同样复现；`sleep` 进程则会在 CONT 时死于 TERM）——所以 SIGSTOP 卡死的旧实例 CONT 后需再发一次 TERM 或 kill；watchdog 的 TERM→3s→KILL 路径不受影响（KILL 不可捕获）。

## [2026-12-18T10:15:30+08:00] evidence: deploy 快速返回实现与验证（单测 / :18787 沙箱）
- internal/deploy：`TestRunDefaultReturnsWhileOldStillDraining`（SIGTERM 后旧实例存活且已关监听器：Run 1s 内返回 nil、旧实例仍活、无 killed/rollback、stderr 含 `[42]`、`15m0s`、`draining`、`--wait-drain` 且无 WARNING；DrainTimeout 设为 1h 证明不被等待）、`TestRunDefaultNoteNamesServeArgsCap`（serve args `--shutdown-timeout 20m0s` → 打印 `within 20m0s`）、`TestRunDefaultWarnsWhenOldListenerStaysOpen`（旧实例忽略 TERM 仍监听：返回 nil + WARNING 含 `still holds a LISTEN socket` 与 `[42]`，不 kill）、`TestRunWaitDrainWaitsForOldToFinish`（旧实例 5 次轮询后退出：等满、返回时旧实例已死、无 killed、stderr 含 `exited after`）、`TestRunDrainBudgetExhaustedSIGKILLLastResort`（`--wait-drain` 下卡死：等满预算后恰好一次 SIGKILL 且最后一步，WARNING 含 `last resort`）、`TestMakefileDeployOrder` 增序断言。cmd/agentvault `TestDeployFlagsDefaults`（`--wait-drain` 默认 false、`--prev-bin` 默认空）。
- :18787 沙箱（沙箱 HOME、memory 后端、`--quota-poll=false`）：① 默认 deploy，慢请求在途：**0.06s 返回**，打印 `old proxy [54062] signalled: still draining … within 15m0s …`；随即 `cp bin/agentvault bin/agentvault.prev` 与 `status`（pid 54085 running=true）都成功，此时旧 54062 仍活；排空期间 healthz 30/30 个 200；慢客户端完整收到 `HTTP/1.1 404`；旧实例 4.79s 后 `drain: complete` 退出，proxy.log 留痕。② `--wait-drain`：打印 `waiting up to 16m0s` → 5.248s 后 `exited after 5.248s; its in-flight requests finished`，返回耗时 5.34s，慢客户端完整。③ 旧实例 `kill -STOP` 后默认 deploy：10s 探活预算后 `WARNING: old proxy [54315] still holds a LISTEN socket 10s after SIGTERM and will keep new connections — inspect or kill it` + 交接行，10.11s 返回；`kill -CONT` 后旧实例仍活仍监听（TERM 在 STOP 期间丢失，见 decision 条目），再发 TERM 即 0s 排空退出。清理后 18787 零监听。
- 验证：gofmt 干净、`go vet ./...`、`go test ./...` 11 包全绿。

## [2026-12-18T10:20:00+08:00] publish: PR #17 追加「deploy 默认快速返回 + --wait-drain」，CI 绿（不合并不部署）
- 推送 68cfe2f feat(deploy) + 5793e7e docs 到同一 PR #17（https://github.com/zhezhe-star/AgentVault/pull/17）；PR 描述「合并后的部署步骤」改为默认不等待排空、`.prev` 刷新安全性分析与 macOS SIGSTOP 丢 TERM 备注。
- CI：run 50207561783 test job PASS（29s，ubuntu）；日志核对 TestRunDefaultReturnsWhileOldStillDraining / TestRunDefaultNoteNamesServeArgsCap / TestRunDefaultWarnsWhenOldListenerStaysOpen / TestRunWaitDrainWaitsForOldToFinish / TestRunDrainBudgetExhaustedSIGKILLLastResort / TestMakefileDeployOrder / TestDeployFlagsDefaults 在 Linux 上均实际执行通过。mergeable、无评审意见。
- 待协调者：合并批准后从 main 主 checkout `make deploy`（秒级返回；旧实例后台排空，proxy.log 留痕）。
