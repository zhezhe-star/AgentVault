# 上游 429 分级（quota vs concurrency）

2026-12-01 的额度类 429 风暴暴露的问题:primary/secondary 两把 key、两个模型同时
429 长达 6 分钟——上游(GLM)按**账号/套餐**维度计 5h 滚动窗口额度,而不是按 key 或
模型。原有的单一 2 秒短冷却把"并发类"和"额度类"混在一档,窗口没回血时只会空转重试。

## 分级规则(代码 `internal/proxy/server.go`)

上游 429 由 `classifyRateLimit` 分为两类:

| 类别 | 判定 | 冷却 | 熔断计数 | 客户端 message |
|---|---|---|---|---|
| 额度类(quota) | body 命中 `quotaMarkers`(含通用词 + 智谱码 `1302`/`1305`,**待实测校准**) | 上游 `Retry-After`,无则 `DefaultQuotaCooldown`(5 分钟) | **不递增**(换 key/模型无效,是账号级额度) | "账号额度窗口打满,预计 X 分钟后恢复" |
| 并发类 | 其余 429 | `DefaultShortCooldown`(2 秒,有 `Retry-After` 则按其值) | 正常递增,3 次熔断 | "并发限流,请稍后重试" |

401/403(鉴权/额度失效)与其余 5xx 保持既有 60s 冷却逻辑,不变。

全 key 冷却时的响应沿用 429 + `Retry-After` + usage 记录,`Retry-After` 取最早
恢复的 key 的剩余冷却,并由 `router.retryAfter` 报告该 key 的类别以选择 message。

## 上游 body 落库

每次上游 429 都会在 `usage_records.upstream_body` 落一条截断(前 512 字节)的
上游响应体,连同 `provider_id`/`key_id`/`model`/`created_at`。该字段只作诊断,
绝不透传给客户端;合成的全冷却 429 响应只含分级后的 message。

## 如何确认智谱额度类 429 的真实 error code(实测校准步骤)

`quotaMarkers` 里的 `1302`/`1305` 是常见智谱限流码的**占位默认值**,需要用真实
流量确认:

1. **触发**:等下次额度类 429 风暴(或主动把某账号的 GLM 用量打到窗口上限,持续
   请求直到连续 429 超过 1 分钟且换 key 无效)。
2. **读取**落库的上游 body:

   ```sh
   sqlite3 ~/.config/agentvault/agentvault.db \
     "SELECT created_at, key_id, model, upstream_body
      FROM usage_records
      WHERE status = 429 AND upstream_body != ''
      ORDER BY id DESC LIMIT 20;"
   ```

3. **比对**:看真实 body 的 `error.code` / 文案是否被现有 `quotaMarkers` 命中
   (若 body 里含 `quota`/`threshold`/`1302`/`1305` 之一即命中;可临时把
   `AGENTVAULT` 指向测试环境,或在单元测试 `TestClassifyRateLimit` 里加该 body
   的用例验证)。
4. **校准**:把真实 code 加进 `internal/proxy/server.go` 的 `quotaMarkers`,删除
   证实不出现的占位码,并在 `TestClassifyRateLimit` 里固化一条真实 body 用例。

判定为额度类的直接证据:落库记录里 quota 类 429 之后,同一账号两把 key 在
`Retry-After`(或 5 分钟)内全部处于冷却、期间无任何成功请求。
