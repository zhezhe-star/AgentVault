# AgentVault

AgentVault 用于集中管理 AI 应用和 Agent 所依赖的第三方模型服务商 API 密钥，目标是降低密钥泄露风险，并在密钥已经泄露或疑似泄露时支持快速吊销、切换和恢复。

## 项目背景

2026 年 10 月，开源 AI 编程助手 OpenCode 发生一起第三方服务商 API 密钥泄露事件。据报道，一套处于停用流程但尚未彻底关停的遗留系统遭到未授权访问，Console 工作区中托管的第三方服务商 API 密钥可能已经暴露，受影响用户约占 OpenCode Console 用户的 1.4%。部分用户在收到官方通知前，已经先收到 OpenAI、Anthropic、Google Cloud 等平台的异常用量提醒或高额账单。

该事件暴露出集中托管 API 密钥的核心风险：平台为了提供路由、计费、审计等能力，将多家服务商密钥汇聚到一个控制面；一旦该控制面被攻破，密钥会被一次性放大成多个用户账户的资金损失。同时，已经“准备下线”但仍保存凭据的系统会继续构成攻击面。真正有效的止损方式也不是修改平台密码或在客户端删除配置，而是到服务商控制台吊销旧密钥、签发并替换新密钥。

完整的背景记录见 [`docs/PROJECT_BACKGROUND.md`](docs/PROJECT_BACKGROUND.md)。

## AgentVault 要解决的问题

- **密钥集中但可隔离**：不同应用、Agent、环境、工具可以使用独立凭据，避免一把密钥跨多个系统复用。
- **最小权限与用量可观测**：为每把密钥绑定明确用途和消费上限，跟踪异常请求量与费用增长。
- **泄露后的快速切换**：当密钥泄露或疑似泄露时，支持一键禁用旧密钥、切换到新密钥，并让依赖方自动恢复。
- **下线不残留风险**：系统或工作区退役时，强制执行凭据失效、访问关闭和数据清理，并保留可审计记录。

## 快速上手

AgentVault 是一个**本地**密钥保险箱 + 回环代理：API key 只存 OS 钥匙链（macOS Keychain 等），数据库里只有引用；AI 客户端指向本地代理，代理在内存中解密并注入真实密钥。明文 key 不落任何配置文件。

### 1. 安装

```bash
git clone https://github.com/zhezhe-star/AgentVault
cd AgentVault && go build -o bin/agentvault ./cmd/agentvault
export PATH="$PWD/bin:$PATH"
```

### 2. 录入 provider 与 key（key 不落盘，进 OS 钥匙链）

```bash
agentvault provider add bigmodel \
  --base-url https://open.bigmodel.cn/api/paas/v4 \
  --anthropic-base-url https://open.bigmodel.cn/api/anthropic

# 管道输入，不回显、不进 shell history：
printf '%s' "$MY_GLM_KEY" | agentvault add-key bigmodel --key-id primary
agentvault provider add-model bigmodel glm-5.3-flash --key-id primary
```

### 3. 启动代理（仅绑定 127.0.0.1）

生产重启（包括服务已停止、pid 文件残留的情况）一律走 `make deploy`，不要手工执行 `serve --daemon`。先在 main 主 checkout 复核分支，再部署：

```bash
cd AgentVault               # main 主 checkout
git branch --show-current   # 必须是 main
make deploy
```

`make deploy` 的实际顺序（Makefile 已固化，PR #14 起为无损热切换）：

1. `go build -o bin/agentvault ./cmd/agentvault` 重新构建（构建失败在触碰线上 proxy 之前就中止）；
2. 分支守卫：非 main 主 checkout 直接拒绝并退出；
3. 若 `bin/agentvault.prev` 不存在，先把当前二进制备份为回滚版本；
4. `agentvault deploy --serve-args scripts/serve.args --prev-bin bin/agentvault.prev` 执行升级：新实例经 `SO_REUSEPORT` 与旧实例并行绑定 `:8787`，每 200ms 探活（上限 10s），确认新实例 listening 后才向旧实例发信号排空；若并行绑定失败（例如从旧版无 REUSEPORT 的二进制首次升级），回退到 stop→start；
5. 任一失败路径都会用 `bin/agentvault.prev` 回滚到上一版本（回滚实例用同一份 `scripts/serve.args` 启动），绝不把线上留在不可用状态；
6. 用当前二进制刷新 `bin/agentvault.prev`，最后打印 `agentvault status`。

**启动参数单一来源**：生产 proxy 的全部 `serve` 参数写在 `scripts/serve.args`（一行一个 argv，`''` 表示空串参数，`$HOME` 会展开）。`make deploy`（经 `agentvault deploy --serve-args`）与 §3.1 的 watchdog 救援都从这个文件取参数，两处读取方式一致（`internal/deploy` 的 parity 测试守住）。要改生产启动参数只改这个文件——deploy 起的新实例、回滚实例与 watchdog 拉起的实例自动一致；注意只写 `bin/agentvault.prev` 也认识的 flag，否则回滚会因 unknown flag 失败。`--daemon` / `--takeover` 由启动方追加，不要写进文件。

**pid 文件的所有权**（`~/.config/agentvault/proxy.pid`）：只有「pid 文件空闲 / 记录的进程已不存在 / 记录的就是自己 / deploy 热切换接棒」这四种情况，serve 进程才会把自己写进去，并且只在退出时文件仍写着自己才删除。同数据目录的临时前台 `serve`（例如另起端口调试）不会覆盖也不会删掉在线 daemon 的记录。`serve --daemon` 对记录的进程已不存在的 stale pid 直接替换，不再报 `proxy already running`。

启动后独立复核（daemon 会脱离启动会话，跨命令复核才算真正就绪）：

```bash
agentvault status                                                        # running=true，pid 与 deploy 输出一致
lsof -nP -iTCP:8787 -sTCP:LISTEN                                         # 仅监听回环地址
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8787/             # 200
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8787/v1/models    # 200
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8787/admin/routing # 200
```

排障（PR #14 起）：`agentvault deploy` 对「pid 文件里的进程已不存在」会直接走全新启动，不再因 stale pid 卡住。遇到疑似「断掉」先按下面顺序判断，多数情况服务其实还在：

```bash
agentvault status                            # running=true 即进程健在
lsof -nP -iTCP:8787 -sTCP:LISTEN              # 有输出即仍在监听
curl -sS -m 5 http://127.0.0.1:8787/healthz   # 探活
curl -sS -m 5 -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8787/  # 200 即正常
```

pid 文件丢失不影响判断：`agentvault status` 发现 pid 文件缺失或记录的进程已不在时，会探 `/healthz`，健康就把端口上那个 proxy 监听进程认领回来（打印 `adopted live listener pid N`）并补写 pid 文件，所以 `stop` / `make deploy` 重新看得见它。`agentvault deploy` 同理——pid 文件没有可用记录时先看端口，发现未被记录的 proxy 监听进程就把它当作要退役的旧实例：新实例 listening 后再排空它，而不是在它旁边再起一个（`SO_REUSEPORT` 下两个实例会同时分流量，旧的永远不退）。端口上有多个 proxy 监听进程时 `status` 会列出 pid 并提示 `make deploy`，deploy 会把全部旧实例排空。

如果 `status` 显示 stopped 且端口无监听，再执行 `make deploy` 拉起（§3.1 的 launchd watchdog 通常会先一步自动拉起）。另外上游 429/502（智谱侧限流或超时）会在 `usage_records` 里留痕，客户端断连也可能是被限流而非 proxy 挂掉——用 `agentvault usage --json --limit 20` 看最近请求状态再判断。

一次性前台调试可直接用 CLI（不用于生产重启）：

```bash
agentvault serve --daemon   # 127.0.0.1:8787
agentvault status           # pid / 冷却 key / 熔断 key / provider 计数（--addr 可指向其它端口，如 :8788）
```

**本地构建与部署纪律**（Makefile 已固化）：

- `make deploy` —— 生产升级，**只允许在 main 主 checkout 执行**（非 main 分支会被拒绝并退出）。构建 → 替换 `:8787` 的存活 proxy → 打印 status。
- `make serve-dev` / `make stop-dev` —— 开发分支/worktree 专用：测试端口 `:8788` + 独立数据目录 `~/.config/agentvault-dev`（首次自动从生产库播种，钥匙链全局共享故无需重录 key），绝不触碰生产实例。
- 日常验证跑 `make lint`（fmt + vet + test）；不要在开发 worktree 手工对 :8787 执行 `serve --daemon`。

### 3.1 崩溃自愈（macOS launchd 守护）

`~/Library/LaunchAgents/com.agentvault.watchdog.plist`（仓库内副本：`scripts/com.agentvault.watchdog.plist`）每 30 秒跑一次 main checkout 的 `scripts/watchdog.sh`：只探 `/healthz`，健康则零动作；确认 proxy 真挂了（pid 不存活）才清掉 stale pid 并用 `serve --daemon` 拉起，日志写入 `~/.config/agentvault/watchdog.log`。

救援启动的参数与 `make deploy` **同一来源**：脚本通过 `scripts/serve-args.sh` 读取 `scripts/serve.args`（§3「启动参数单一来源」），拉起时带全套参数（`--queue-timeout` / `--quota-poll` / `--affinity-ttl` / `--events-path` / `--offpeak-*` 等），探活地址也取自同一文件的 `--addr`。此前救援只带 `--addr`，一旦真由 watchdog 拉起，auto 模式的观测、亲和与配额轮询会静默退回默认值。`watchdog.log` 的拉起记录会写明实际参数，便于对账。

之所以不直接让 launchd 用 KeepAlive 托管 server 进程：`make deploy` 的热切换会在旧实例仍监听时启动新实例（SO_REUSEPORT），再由 deploy 自己回收旧 pid；被 launchd 接管的进程会在 deploy 期间被复活并争抢端口。守护脚本避开这个窗口，只在真正 down 时介入。

安装 / 恢复守护（从 main 主 checkout）：

```bash
cp scripts/com.agentvault.watchdog.plist ~/Library/LaunchAgents/
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.agentvault.watchdog.plist
```

维护命令：

```bash
launchctl print gui/$(id -u)/com.agentvault.watchdog   # 查看状态
launchctl bootout gui/$(id -u)/com.agentvault.watchdog # 暂停守护
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.agentvault.watchdog.plist  # 恢复
tail -f ~/.config/agentvault/watchdog.log             # 观察拉起记录（含实际启动参数）
```

用户级 LaunchAgent（非 LaunchDaemon）是必须的：keys 存在 macOS Keychain，只有登录用户会话能访问。

### 4. 接入客户端（OpenAI 或 Anthropic 协议均可）

OpenAI 协议（如各 CLI 的 `OPENAI_BASE_URL`）：

```bash
export OPENAI_BASE_URL=http://127.0.0.1:8787/v1
export OPENAI_API_KEY=agentvault-local-placeholder   # 占位符，真 key 在钥匙链
```

Anthropic 协议（如 Claude Code 的 `~/.claude/settings.json`）：

```json
{
  "env": {
    "ANTHROPIC_BASE_URL": "http://127.0.0.1:8787",
    "ANTHROPIC_AUTH_TOKEN": "agentvault-local-placeholder"
  }
}
```

代理按请求体里的 `model` 字段路由到对应 provider/key，透传请求与响应（含 SSE 流式），只替换凭据头。

### 5. 用量观测与配额

```bash
agentvault usage --model glm-5.3-flash --since 1h   # 按/provider/key/模型/时间过滤
agentvault usage --json --limit 20
agentvault provider quota bigmodel --scope provider --window 1h --max-tokens 100000
# 滚动窗口超限后的下一请求返回 429（agentvault_quota_exceeded），并记入 usage
```

控制台：浏览器打开 <http://127.0.0.1:8787/>，三级视图 provider → key → 模型（累计真实 token 数）。

### 路由与容错

- 多 key 按 weight 轮询；上游 429/5xx 时该 key 冷却并同请求内 failover。
- 连续 3 次失败触发熔断（默认 5 分钟），到期后半开探测，成功闭合、失败重开。
- 所有请求（含 429/上游失败）每调用一条 usage 记录，跨重启持久化。

### 安全模型

- key 明文只存在于两处：OS 钥匙链、代理进程内存（TTL 缓存 5 分钟）。
- SQLite 仅存 `secret_id` 引用；AES-256-GCM 信封加密数据加密密钥（DEK）本身也在钥匙链。
- 代理仅绑回环地址；日志在构造上不含 header/body/key。
- `leakscan` 测试将合成 key 走完整管线后扫描 DB 字节、源码树与输出，断言零泄漏。

设计细节见 [docs/design/architecture.md](docs/design/architecture.md)，同类项目调研见 [docs/design/survey.md](docs/design/survey.md)。
