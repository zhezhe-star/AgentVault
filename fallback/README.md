# agentvault-fallback — DeepSeek 兜底路由

与 auto 网关刻意隔离的兜底代理:独立 Go module(不 import 主代理任何包)、独立二进制、独立 launchd 标签 `com.agentvault.fallback`、独立数据目录 `~/.config/agentvault-fallback`、独立端口 8789。

- **做小做笨**:没有决策层、SQLite、配额轮询、待决通道、并发闸门、冷却。只做协议转发。
- **只监听回环地址**,拒绝绑定其他地址。
- **密钥**:启动时直接读主代理写入的钥匙串条目(service `agentvault`,account `deepseek/main`),不复制第二份,不落盘。日志只有方法/路径/状态码/耗时/模型名。

## 接口

| 路径 | 上游 |
|---|---|
| `POST /v1/messages` | `https://api.deepseek.com/anthropic`(Anthropic 协议) |
| `POST /v1/chat/completions`、`POST /v1/responses` | `https://api.deepseek.com`(OpenAI 兼容) |
| `GET /healthz` | — |

模型名规则:请求体 `model` 以 `deepseek` / `deepseek-` 开头则原样透传;其他名字(如 `auto`、`auto-deep`、`auto-bg` 或 GLM 模型名)改写为默认模型 `deepseek-flash`(可用 `-model` 覆盖)。响应带 `x-agentvault-route: fallback/deepseek/<上游模型名>`,一眼可辨当前在兜底上。

该账号可用模型(2026-12-07 实测):`deepseek-flash`、`deepseek-v4-pro`。**没有** `deepseek-chat`。

## 安装 / 卸载(owner 合并后自行执行)

```sh
make fallback-install     # 构建 + 加载 LaunchAgent + healthz 自检
make fallback-uninstall
```

不装时也可以手动跑(fallback 是独立 module,要在 fallback 目录内构建):

```sh
cd fallback && go build -o ../bin/agentvault-fallback . && ../bin/agentvault-fallback
```

## 出事时怎么切(不替 owner 改,以下是步骤)

### Claude Code(`~/.claude/settings.json`)

Claude Code 没有按模型名配地址的机制——`ANTHROPIC_BASE_URL` 是全局的,所以切地址和切模型名要么一起改、要么分开改,都只动 `env` 下这几行:

切到兜底(建议连模型名一起,避免 `auto` 名字又被别的机制解释):

```json
"env": {
  "ANTHROPIC_BASE_URL": "http://127.0.0.1:8789",
  "ANTHROPIC_AUTH_TOKEN": "<保持原值不动>",
  "ANTHROPIC_DEFAULT_OPUS_MODEL": "deepseek-flash",
  "ANTHROPIC_DEFAULT_SONNET_MODEL": "deepseek-flash",
  "ANTHROPIC_DEFAULT_HAIKU_MODEL": "deepseek-flash"
}
```

- 兜底代理会把非 DeepSeek 模型名(包括 `auto`)改写成 `deepseek-flash`,所以只改 `ANTHROPIC_BASE_URL` 一行也能切过来;兜底代理会回 `x-agentvault-route` 头确认。
- 切回:把 `ANTHROPIC_BASE_URL` 改回 `http://127.0.0.1:8787`,`ANTHROPIC_DEFAULT_*_MODEL` 改回 `auto` / `auto-deep` / `auto-bg`。

### Codex(`~/.codex/config.toml`)

先加一个 provider 条目(一次性的):

```toml
[model_providers.agentvault-fallback]
name = "agentvault-fallback"
base_url = "http://127.0.0.1:8789/v1"
```

切到兜底:只改一行

```toml
model_provider = "agentvault-fallback"
model = "deepseek-flash"   # 或保持原模型名,兜底会改写
```

切回:`model_provider` 改回原来的值(例如指向 `http://127.0.0.1:8787/v1` 的 provider),`model` 改回 `auto`。

## 与主代理的隔离

- 主代理 watchdog(`com.agentvault.watchdog`)只探测 8787 和自己的 pid 文件,没有按进程名批量杀的逻辑,不会误伤兜底;兜底 KeepAlive 由自己的标签管理,与 `make deploy` 的 SO_REUSEPORT 热切换互不相干。
- 兜底二进制安装在 `~/.config/agentvault-fallback/bin/`,不依赖仓库 checkout 的存在。
