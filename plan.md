# plan.md — Issue #2：基于 local api key 的流量控制后台

状态：**approved**（2026-11-17 决策节点 1 获用户批准）

## 背景

AgentVault 定位为本地加密 API key 管理项目（起因：OpenCode 密钥泄露事件，见
`docs/PROJECT_BACKGROUND.md`）。Issue #2 要求在密钥管理之上分出「本地路由管理 +
流量管理」模块：本地代理进程对外提供统一 OpenAI 兼容入口，对内管理多个 Provider
的真实 API key（明文永不落盘/不进代码）。

## 技术栈决策

- **语言：Go**（用户指定倾向）。
- 参考/借鉴项目（M1 任务 A1 中深入调研并落文档）：
  - [QuantumNous/new-api](https://github.com/QuantumNous/new-api)（Go，one-api 系，多 key 路由 + 配额 + 用量）
  - [songquanpeng/one-api](https://github.com/songquanpeng/one-api)（new-api 上游，渠道/令牌模型参考）
  - [bricks-llm](https://github.com/bricks-llm/ai-gateway)（Go，API key 管理网关参考）
  - [LiteLLM](https://github.com/BerriAI/litellm)（Python；不引入运行时依赖，仅参考其路由/降级语义）
  - 多 key 轮换 + cooldown 模式（Reddit 上开源 Go 插件实践，见 run-log 引用）
- OS 钥匙链：Go 侧用 `zalando/go-keyring`（macOS Keychain / libsecret / Windows Credential Manager）。
- 元数据与用量存储：SQLite（只存密文引用与用量数字，绝不存明文 key）。

## 目标状态

完成后：用户通过 `agentvault` CLI 录入一次 Provider 及其 key（进 OS 钥匙链），
启动本地代理后，任意 OpenAI 兼容客户端把 base_url 指向 `http://127.0.0.1:<port>`
即可用请求；代理按策略在多把 key/多个 provider 间路由、故障切换与冷却，并把
每次调用的 token 用量记入本地库供查询与限额。

## 「完成」的度量判据（外部视角优先）

**外部可感知判据（真机）**

1. **M2 末真机迁移**：`~/.claude/settings.json` 中不再出现 GLM key 明文
   （`grep` 对比前后 + .bak diff 记入 run-log）；迁移后的 Claude Code 经代理完成
   一次真实会话；浏览器打开控制面首页能看到该 provider、key 与模型的真实数据
   （截图进 `docs/tasks/`，同时复制到 worktree 根 `tmp-m2-screenshots/`）。
2. **M3 末真实流量证据**：前端 token 统计显示的是迁移后真实使用的累计值
   （非 mock），与 `agentvault usage` 查询一致；配额真实生效一次（可观测的 429）。
3. **M4 末清零复核**：扫描器真机运行输出本地明文 key 落盘点为 0（run-log 附
   扫描输出），`.zshrc`/litellm/codex 全部迁移完成。

**内部工程判据**

4. `go test ./...` 全绿，含密钥泄漏扫描测试（断言仓库、日志、SQLite 内容、代理响应中不出现明文 key）。
5. 端到端冒烟：CLI 录入 mock provider（本地 httptest 上游）→ 代理启动 → curl 发起 chat completion → 返回 200 且响应为 OpenAI 格式。
6. 多 key 路由用例：上游对 key A 返回 429 → 代理自动切 key B 成功，且 A 进入冷却不再被选。
7. 用量用例：调用后 `agentvault usage` 能查到 provider/model/tokens 记录；quota 超限请求被 429 拒绝。
8. `go vet ./...`、`gofmt -l .` 干净。

## 非目标（本轮不做）

- 不做多用户/网络多租户：代理只监听 127.0.0.1，单机单用户。
- 不做计费/成本换算报表（只记 token 数）。
- 不引入 LiteLLM/Python 运行时依赖。
- 不做云端同步、团队共享 key。
- 不追求覆盖全部 provider 私有 API 格式，仅 OpenAI 兼容格式（+ 可配置 base_url 的 OpenAI 兼容上游）。

## 「上线」与反馈数据时间线（2026-11-17 评审：验收必须外部可感知）

本项目首要目标是**清理本地明文 key**，所以「上线」= 本机真实使用（dogfood）：

- **M2 末 = 第一次上线**：真机替换第一处明文（`~/.claude/settings.json` 的 GLM
  key → 代理），Claude Code 经代理实际工作；代理从此常驻，用量库开始积累真实
  feedback 数据。控制面前端 v0 同步上线，展示真实数据。
- **M3 末**：配额/熔断在真实流量下验证；前端 token 统计展示真机数据。
- **M4 末 = 最终验收**：`~/.zshrc`、litellm config、codex MCP 全部迁移，扫描器
  复核本地明文 key 清零 —— 项目首要目标的可感知完成。

## 控制面前端（v1 必含）

Go 二进制内嵌静态页（`net/http` + embed，无重型前端框架），本地
`http://127.0.0.1:<port>/` 展示三级视图（真机数据，禁止 mock 数据演示）：

1. 有哪些 provider；
2. 每个 provider 的每把 key 挂了哪些模型；
3. 每个模型累计消耗的 token 数。

## 明文迁移策略（按消费方式三分类，2026-11-17 基于真机扫描确认）

本地已确认的明文落盘点：`~/.zshrc`（ARK_API_KEY export）、`~/.claude/settings.json`
（ANTHROPIC_AUTH_TOKEN + BASE_URL）、`~/.config/litellm/config.yaml`（model_list 明文
api_key）、`~/.codex/config.toml`（MCP server env 块：ark / Z_AI key）。

| 分类 | 判据 | 处理方式 |
|---|---|---|
| **proxy-attach** | LLM chat 流量、客户端支持改 base_url（claude settings、zshrc ANTHROPIC_*、litellm config） | key 入钥匙链，base_url 改指向 `agentvault serve`，明文从配置删除 |
| **run-inject** | 非 LLM 的工具/MCP 服务凭据（codex MCP env 块等），消费方直连自己的 API，代理无法居中 | `agentvault run --env VAR=ref:... -- <cmd>` 启动时解密注入环境变量；一工具一专用 key，爆雷单独吊销 |
| **compliant** | 走 os.environ/secret manager 引用，无明文落盘 | 不处理，报告中标注即可 |

扫描器输出必须带分类标签；import 改写只动前两类，且必须先预览确认 + .bak 备份。
改写用户点文件（.zshrc、settings.json 等）前必须单独获得批准（决策节点 3）。

## 约束与不变式

- **明文 key 只存在于 OS 钥匙链与进程内存**；不进源码、配置文件、日志、SQLite、错误信息、测试 fixture（测试用假 key 格式即可）。
- 仓库开源友好：无硬编码凭据、无个人路径依赖、CI 可跑。
- 代理默认仅绑定 `127.0.0.1`，不做鉴权旁路；如后续加 token 鉴权另立任务。
- SQLite schema 变更走迁移文件，不直接 ALTER 破坏兼容。

## 失败模式与回滚

| 失败模式 | 缓解/回滚 |
|---|---|
| keyring 在 CI/Linux 无桌面环境不可用 | 抽象 `SecretStore` 接口；CI 用可注入的内存/file 后端（file 后端仅限测试，文档明确标注不安全） |
| 上游全部 key 失效/冷却 | 代理返回明确 503 + 错误体，客户端可感知；不 crash |
| SQLite 用量写坏/锁死 | WAL 模式 + 每里程碑备份 `*.db`；schema 迁移可回退 |
| 代理 panic/泄漏内存 | 每请求 recover + 结构化日志；里程碑全量测试 |
| 加密实现自造轮子出错 | 只用标准库/成熟库（AES-GCM via stdlib），密钥派生逻辑保持最小并加测试 |

## 里程碑划分

### M1 — Provider 核心与加密存储（约 6 任务）
Provider 实体模型、SQLite schema（迁移机制）、`SecretStore` 抽象 + go-keyring 实现、
AES-GCM 数据加密层、控制面 CLI（provider add/list/show/revoke）、密钥泄漏扫描测试。
**验收证据**：`go test ./...` 含泄漏扫描全绿；CLI 端到端录入/吊销演示输出。

### M2 — 本地代理、多 key 路由与第一次真机上线（约 7 任务）
OpenAI 兼容 HTTP 代理服务（127.0.0.1）、进程内取 key 注入上游请求、
轮询/加权路由策略、429/5xx 故障切换与 key 冷却、streaming (SSE) 透传、
**控制面前端 v0**（provider → key → 模型三级视图，内嵌静态页，此时 token 列
可为 0）、最小迁移路径（手工方式：把 `~/.claude/settings.json` 的 GLM key 录入
钥匙链并指向代理）。
**验收证据（外部可感知）**：mock 上游集成测试矩阵全绿；**真机替换第一处明文**
——settings.json grep 前后对比 + Claude Code 经代理真实会话 + 前端展示真实
provider/key/模型（截图），全部记入 run-log。

### M3 — 用量统计、流量控制与前端数据闭环（约 5 任务）
调用级用量记录（provider/model/tokens/latency/status）、`agentvault usage` 查询、
per-provider / per-key 配额（窗口期 + 超限 429）、熔断统计与冷却观测、
前端 token 统计接入真实用量库（三级视图第 3 层生效）。
**验收证据**：配额/用量测试全绿；前端展示迁移后真实流量累计 token（截图），
与 usage CLI 一致。

### M4 — 明文迁移与接入替换（约 5 任务）
按消费方式三分类的明文扫描器（proxy-attach / run-inject / compliant）、
import 导入（预览→确认→改写+.bak）、proxy-attach 接入改写（base_url 指向代理、
shell rc 注释化）、`agentvault run` 环境变量注入（MCP/工具凭据场景）、
迁移报告。**验收证据**：fixture HOME 下的扫描/导入/改写集成测试全绿；
真机试运行记录进 run-log（改点文件前经决策节点 3 批准）。

## 熔断参数

同一修复连续失败 **N=3** 次即停，写 failure 诊断条目等人指示。

## 技术方案要点

- 目录：`cmd/agentvault`（CLI+代理入口）、`internal/provider`（实体+存储）、
  `internal/secret`（SecretStore）、`internal/crypto`（AES-GCM 信封加密）、
  `internal/proxy`（HTTP 代理+路由）、`internal/usage`（用量+配额）。
- key 组织：`provider → keys[]`，每把 key 独立 secret 条目（keychain service
  `agentvault/<provider-id>`，account = key-id），DB 只存 key-id、状态、权重、冷却元数据。
- 信封加密：数据密钥（DEK）存钥匙链，AES-GCM 加密 DB 内可能残留的敏感字段（如 base_url 中的凭据参数）；key 本体不进 DB。
- 路由：默认 round-robin + cooldown（429 → 冷却 60s 可配）；每 key 独立熔断计数。
- CLI 框架：`spf13/cobra`；配置：`~/.config/agentvault/config.toml`（不含任何密钥）。

## M6 — 网关 auto 模式（owner 批准 2026-11-25, item 21；设计依据 docs/design/auto-mode.md §12）

块划分（每块完成后过里程碑决策节点 2，等人验收）：

- **M6-A** = M6-1（plans 表 + 价格/系数人工表 + verified_at）、M6-2（internal/auto
  决策层骨架：档位规则 v1 + 黑名单 + decision 记录）、M6-3（配额感知：GLM 隐藏
  接口客户端 + json 兜底 + 推断）。本块先做 M6-1/M6-2。
- **M6-B** = M6-4（缓存亲和：会话头识别 + 绑定表 + 代价函数）、M6-5（router 改造：
  设计稿 §10 五项）。
- **M6-C** = M6-6（owner 决策通道：pending/approve/deny，溢出唯一入口）、M6-7
  （错峰窗口配置 + 闲时放宽）、M6-8（观测面：usage 字段/响应头//admin 面板）。
- **M6-9** = 两周真实流量校准期 → 调参复盘（run-log 记录数据）。

实施纪律：devflow 三件套照旧；每步 lint+tests 绿；:8788 dev 端口先验；显式别名
直通行为回归不变；部署上线前过决策节点。

### M6-B 实施注记（2026-11-27）

- **M6-4 缓存亲和**：会话头优先级 x-claude-code-session-id > x-parent-session-id
  （父优先于子）> x-session-id > session-id，值须 ≥8 位 `[\w-]` 否则跳过该级；
  session → (provider, key, model) 绑定表纯进程内存（永不持久化），TTL 默认 2h
  （serve `--affinity-ttl` 可配，daemon 透传）；绑定失效条件 = TTL 过期 或 目标
  不健康（key 冷却/熔断或不再服务该模型）；粘性在 Decide 尾部生效（绑定且健康
  → 目标强制回绑定模型，reason 标 "sticky session kept"），重绑代价 = 估算丢失
  前缀缓存 tokens（ContextChars/4），记 usage `cache_rebind_cost` 并标
  matched_rule `/rebind`；能换 key 解决的不换 provider 由 router.acquirePreferred
  （绑定 provider 优先、其余 provider 兜底）保证。
- **M6-5 router 五项**：① cooldownState(model) 锁内只读快照（allCooling/soonest/
  breaker）；② 别名改写沉到 pick 之后逐 candidate 执行（candidate 携带该
  provider 自己注册的 upstream id，废除前置 first-match 改写，回归测试先行）；③
  auto 重判路径：目标别名全冷却 → ReDecide（deep/bg 永不重判；routine 在
  Routine ↔ LongContextTarget 间换目标，跳过不可用/当前）→ 改写 body → 重
  acquire，known() 的 404-vs-429 语义保持；④ gate 账户级并发闸门 auto 不旁路
  （acquirePreferred 复用同一 gate，集成测试验证 auto 排队）；⑤ M6-A 已达成
  （复核项）。

### M6-C 实施注记（2026-11-28）

- **M6-6 owner 决策通道（§7/e247）**：migration 8 追加 pending_decision 表（只
  追加）；internal/provider/pending.go 全套 CRUD（Create/List/Get/HasOpen
  去重/Decide 单条仅从 pending 态/DecideAll/Count）；proxy 侧 resolveOverflow
  = 软档触发（elevated 仅 bg、critical bg+routine、deep 永不）→ deepseek 可用
  性门（vault 行 + active key + probe 反证）→ HasOpenPending 去重 → 落库
  （EstTokens=ContextChars/4，EstCost=tokens/1e6×$0.27 仅展示）→ 事件文件追加
  （internal/auto/events.go，JSONL 0600 只含元数据）。e239：请求本体永不溢出，
  pending 未决按不溢出继续走 GLM；deepseek 不可用降级为 reason 注记不出
  pending。CLI：agentvault auto pending/approve <id|all>/deny <id>（决策同时
  写事件）。Console：/console/api/pending GET 列表 + POST
  {"decision","id"}（id 为数字或 "all"），static/index.html 加待决策卡片
  （批准/拒绝按钮）。
- **M6-7 错峰窗口（§9）**：internal/auto/offpeak.go——LiteLLM 风格
  hours_utc "H-H"（跨午夜 22-2 合法；Start==End 判配置错误 parse 拒绝，保证
  fail-safe 方向是标准档而非全日闲时）、weekdays 0=日..6=六、IANA
  weekday_timezone；内置默认 GLM 周一至五 14-18 UTC+8、DeepSeek 周一至五
  9-12 + 14-18 UTC+8（含周末即闲时）；--offpeak-config 缺省=内置默认，文件
  缺失=默认，解析错误=serve 侧降级空窗口（闲时关停）。off_peak(bool) 落
  usage（M6-A 预留列启用）与响应头；闲时放宽 = router offPeakBoost 钩子，
  serve 装 --offpeak-concurrency-factor（默认 1.5，>=1 校验），仅作用于
  QuotaProvider（GLM）且 glmOffPeak 时 effective limit×factor，per-pick 求值
  （窗口开合无需动 gate），limit<=0（不限）恒 0。
- **M6-8 观测面（§11）**：响应头 x-agentvault-route（provider/upstream，
  全请求）、x-agentvault-decision（tier:rule 缩写）、x-agentvault-off-peak
  （仅入口请求），autoRoute.stampHeaders 在 WriteHeader 前统一打；
  /admin/routing 增 auto 面板 {requests{tier:count}, overflow_candidates,
  pending}；usage off_peak 由 recordUsageCtx 从 decision 透传。
- serve 面：--events-path（默认 <data-dir>/auto-events.jsonl）、
  --offpeak-config、--offpeak-concurrency-factor 均经 serveOptions/execArgs
  daemon 透传；SetDeepSeekProvider 接 --deepseek-provider。

### M6-9 校准复盘产出实施注记（2026-12-16，item 29）

- **复盘结论**（run-log 2026-12-15 review 条目）：判档规则 / 别名语义 / e239 / 错峰
  窗口 / DefaultTargets 均不调参；产出三件修复——[1m] 重绑 ping-pong（bug）、
  proxy.pid 缺失（观测缺陷，连带 stop/deploy 失明）、watchdog 救援丢参（降级风险）。
- **[1m] 重绑根因**（代码 + 生产库只读查询核实）：Decide 尾部亲和块只要「绑定模型 ≠
  新选目标」就用绑定模型覆盖 TargetModel，长上下文重判（≥200k → glm-5.4[1m]）被
  亲和压掉；12-07 的 53 条记录 model 全是 glm-5.4，每条都误标 `/rebind` 并按全上下
  文计 cache_rebind_cost（合计 13.5M 是决策层估算而非实测丢失——生产里两个别名
  upstream 同为 glm-5.4）。同根因还会让绑定 flash 的 routine 会话溢出后仍发 flash
  （flash 拒 >200k）。
- **修法与取舍**：长上下文重判是能力约束，压过亲和——溢出时恰好一次计价 rebind，
  proxy onBind 把 [1m] 写回亲和，会话后续请求 sticky；`/rebind` 与
  cache_rebind_cost 只记「真的换离绑定模型」的决策，保持绑定模型（跳过重选）记
  `sticky session kept X (fresh pick Y skipped)`、代价 0。取舍：会话绑定 [1m] 后上
  下文回落也不回切 glm-5.4（回切白丢缓存，保持安全默认）。未注册 glm-5.4[1m] 别
  名的环境里溢出请求会 404（与未绑定会话的现状一致）。
- **pid 文件所有权**：pid 文件是每个数据目录一个的共享槽位，须有所有者——serve 只
  在「槽位空闲 / 记录进程已亡 / 记录即自己 / deploy 接棒」时写自己，退出时仅在文
  件仍写着自己时删除；`serve --daemon` 对 stale pid 直接替换；`stop` 仅删仍指向被
  停进程的记录。status 在记录缺失时探 /healthz 并认领端口上唯一的 proxy 监听进程、
  补写 pid 文件；deploy 在无可用记录时认领未记录监听并在新实例 listening 后排空
  （否则 SO_REUSEPORT 下旧实例成为永不退役的孤儿）。测试夹具永不对真实端口 lsof。
- **启动参数单一来源**：`scripts/serve.args`（一行一个 argv，`''` 为空串，`$HOME`
  展开）同时供 `make deploy`（`agentvault deploy --serve-args`，回滚实例同参）与
  watchdog 救援（`scripts/serve-args.sh`）读取；Go/bash 两个读取器由 parity 测试
  守住一致。`--daemon`/`--takeover` 由启动方追加。文件只写 prev 二进制也认识的
  flag。
- 12-03 已部署生产的 watchdog 工作与 12-15 复盘条目按主 checkout 原文分两笔提交落
  库；本 PR 不合并、不 make deploy，部署由协调者从 main 主 checkout 执行。

### M7 热切换无损排空实施注记（2026-12-18，item 73）

- **问题**：`make deploy` 热切换下新连接无损（PR #14），但在途请求不无损——12-17 沙箱实测
  （生产二进制副本当旧实例、备用端口、真实流式请求）：空闲切换 254 次探测全 200；有在途
  请求时，一条流式回答数到 433/2500 在 deploy 瞬间被切断，客户端收不到结束事件。
- **根因**（复现：helper 子进程跑真实 `ListenAndServe`，首分片后发 `SIGTERM`，3ms 后流以
  `unexpected EOF` 结束、`ListenAndServe` 11ms 返回、进程退出）：`ListenAndServe` 在子协程
  里调 `srv.Shutdown(5s)`，而 `srv.Serve(ln)` 在监听器关闭后立刻返回 `ErrServerClosed`，
  函数随之返回、进程退出，那 5 秒没人等；且对 LLM 流式回答 5 秒本身也太短。
- **修法**：`serve` 在 `ctx.Done()` 后真正等 `Shutdown` 返回——`Shutdown` 关监听器后轮询到
  所有连接 idle（即所有 handler 返回）才返回，排队中的请求所在的连接同样处于 active，
  故转发中与排队中都在等待范围。上限 `--shutdown-timeout`（默认 `proxy.DefaultShutdownTimeout
  = 15m`：队列 2m + 上游客户端 10m 的最坏情况 12m 之上留余量）；到期退出；排空期间再收
  一发 `SIGTERM`/`SIGINT` 立即退出（`ErrDrainAborted`）。开始 / 完成 / 超时 / 中止各一行
  `log.Printf` 到 stderr，只含计数与时长。
- **deploy 对齐**：`deploy.DefaultDrainTimeout = proxy.DefaultShutdownTimeout + DrainSlack(1m)
  = 16m`，`DrainBudget(serve args 的 --shutdown-timeout)` 在显式更大值时抬高预算；
  `TestDrainBudgetCoversProxyShutdownTimeout` 钉住关系。`drainOld` 打印 signalled / exited /
  每 30s 仍在排空 / 预算耗尽才 `SIGKILL`（WARNING）。
- **pid 记录**：`runProxy` 在排空开始（ctx.Done）与退出时各释放一次（仅当文件仍写着自己）。
  记录标记「在服务的实例」；否则 deploy 回退 stop→start、回滚、watchdog 救援会被排空中的
  进程以 `proxy already running` 挡住。
- **daemon 日志**：`spawnDaemon` 把子进程 stdout/stderr 接到 `<data-dir>/proxy.log`
  （0600 追加）而非 `/dev/null`，排空三行与 panic 栈才留得下来；内容按构造不含请求数据与密钥。
- **不变的东西**：`scripts/serve.args` 未改（不写 `--shutdown-timeout`，默认生效；要写须等
  prev 二进制也认识该 flag）；watchdog.sh 未改——deploy 期间 healthz 由新实例应答，排空中的
  旧实例不在 pid 记录里，卡死路径 TERM→3s→KILL 不受新等待逻辑影响（SIGSTOP 演练验证）。
- **测试**：`internal/proxy/drain_test.go`（test binary re-exec 成子进程 + 慢流式假上游 +
  真 `SIGTERM`，系统分配端口）：在途流完整到 `[DONE]`、新连接被拒、请求结束后才退出；排队
  请求同样做完；超时用例按上限退出；第二发信号中止。`internal/deploy`：预算关系、慢退出不
  KILL、预算耗尽才 KILL 且最后一步、serve args 读上限。`cmd/agentvault`：execArgs 透传、flag
  校验、`runProxy` 排空开始即释放 pid 记录。
- **deploy 默认快速返回（2026-12-18 协调者追加）**：owner 验收口径是「即使有任务进行中更新也要能完成：起新实例接流量，旧实例把在途请求做完」，不需要 deploy 陪着等。`drainOld` 默认在旧实例收到 `SIGTERM`、监听器关闭（`awaitListenersClosed`，探活预算内；仍在则 WARNING——卡死的旧监听器会继续分走新连接）后立即返回成功，stderr 打一行旧 pid 与其排空上限（serve args 的 `--shutdown-timeout`，缺省 proxy 默认）；`--wait-drain` 保留等待 + 每 30s 进度 + 预算耗尽才 `SIGKILL`，`DrainBudget` 只在该路径使用，`TestDrainBudgetCoversProxyShutdownTimeout` 保留。默认路径的超时兜底由旧实例自己的 `--shutdown-timeout` 保证，不依赖 deploy 预算。Makefile deploy 目标因此秒级返回，后两步（刷新 `bin/agentvault.prev`、`status`）立即执行：安全，旧实例跑的是启动时已打开的 `bin/agentvault` 旧 inode，`.prev` 只在下一次 deploy 回滚时作为新进程执行（`TestMakefileDeployOrder` 钉住 deploy→cp→status 顺序且不含 `--wait-drain`）。macOS 实测备注：对 SIGSTOP 中的 Go 进程发 TERM 再 CONT，该 TERM 会丢（最小 Go 程序同样复现，`sleep` 则不会），所以 SIGSTOP 卡死的旧实例 CONT 后需再发 TERM 或 kill——这正是 WARNING 的用途。
