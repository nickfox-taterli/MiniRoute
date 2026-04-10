# MiniRoute - OpenAI/Anthropic 双端点 API 代理

MiniRoute 是一个轻量级的 CLI 代理服务,用于在多个 API Key 之间进行智能轮询分发.它同时兼容 OpenAI 和 Anthropic 两种 API 格式,并将所有请求记录到 JSONL 审计日志中.

理论上,只要上游服务兼容 `/v1/*`(OpenAI 格式)或 `/anthropic/*`(Anthropic 格式)端点,均可使用此代理.

灵感来源于 MiniRoute 项目的密钥轮询策略(`src/sse/services/auth.ts` 中的 sticky round-robin)和审计日志系统(`src/lib/compliance/index.ts`).

---

## 功能特性

- **多 Key 轮询**:Sticky Round-Robin 策略,在连续使用 N 次后自动切换到最久未用的 Key
- **双格式兼容**:同时支持 `/v1/`(OpenAI 格式)和 `/anthropic/`(Anthropic 格式)请求路径
- **流式响应**:完整支持 SSE(Server-Sent Events)流式传输
- **Tool/Function Calling**:透明转发工具调用请求与响应
- **审计日志**:所有请求记录到 JSONL 文件,支持按 action,status,时间范围过滤查询
- **退避机制**:请求失败时自动提升 backoff 等级,成功后逐步恢复
- **零外部依赖**:仅使用 Go 标准库
- **灵活配置**:可只启用 OpenAI 或 Anthropic 其中一种端点

---

## 快速开始

### 编译

```bash
cd go_impl
go build -o miniroute .
```

### 启动代理

```bash
# 使用默认配置启动(监听 127.0.0.1:9090)
./miniroute start

# 自定义参数
./miniroute start -addr :8080 -sticky 5 -audit /var/log/MiniRoute

# 使用配置文件
./miniroute start -config config.json
```

启动后会显示:

```
╔══════════════════════════════════════════════╗
║  MiniRoute v1.0.0                            ║
║  OpenAI/Anthropic 双端点 API 代理            ║
╠══════════════════════════════════════════════╣
║  Listen:   127.0.0.1:9090                    ║
║  Keys:     2                                 ║
║  Sticky:   3                                 ║
║  Auth:     鉴权模式                          ║
║  Audit:    audit_logs                        ║
╠══════════════════════════════════════════════╣
║  /v1/*          -> OpenAI 格式              ║
║  /anthropic/*   -> Anthropic 格式            ║
║  /health        -> 健康检查                  ║
║  /stats         -> Key 池统计                ║
╚══════════════════════════════════════════════╝
```

---

## CLI 命令

### `start` - 启动代理服务

| 参数 | 默认值 | 说明 |
|------|--------|------|
| `-addr` | `0.0.0.0:9090` | 监听地址 |
| `-config` | `config.json` | 配置文件路径 |
| `-sticky` | `3` | 同一 Key 连续使用多少次后轮换 |
| `-audit` | `audit_logs` | 审计日志目录 |

### `keys` - 查看 Key 状态

```bash
./miniroute keys [-config config.json]
```

输出示例:

```
INDEX  MASKED KEY       ACTIVE  TOTAL  FAILED  CONSECUTIVE  BACKOFF
─────  ──────────       ──────  ─────  ──────  ──────────   ───────
0      sk-qWe...w0L0    true    8      0       3            0
1      sk-9Fn...sb_4    true    9      0       2            0
```

### `logs` - 查看审计日志

```bash
# 查看最近 20 条日志
./miniroute logs

# 过滤条件
./miniroute logs -action proxy.openai -limit 50
./miniroute logs -status error
./miniroute logs -offset 10 -limit 10

# 按会话查看
./miniroute logs -sessions

# 指定日志目录
./miniroute logs -dir /var/log/MiniRoute
```

| 参数 | 默认值 | 说明 |
|------|--------|------|
| `-dir` | `audit_logs` | 审计日志目录 |
| `-action` | 空(不过滤) | 按 action 类型过滤 |
| `-status` | 空(不过滤) | 按 status 过滤(`success`/`error`) |
| `-limit` | `20` | 最大显示条数 |
| `-offset` | `0` | 分页偏移 |
| `-sessions` | `false` | 按会话查看 |

### `version` - 查看版本

```bash
./miniroute version
```

---

## API 端点

### 代理端点

| 路径 | 说明 |
|------|------|
| `/v1/*` | OpenAI 兼容格式,转发到配置的 `openai_base_url` |
| `/anthropic/*` | Anthropic 兼容格式,转发到配置的 `anthropic_base_url` |

> 注意:如果对应的 `base_url` 未配置,访问该端点将返回错误.

### 管理端点

| 路径 | 说明 |
|------|------|
| `/health` | 健康检查,返回 JSON `{"status":"ok","keys":2,"total_requests":18}` |
| `/stats` | Key 池统计详情,返回各 Key 的使用次数,失败次数,backoff 等级(需要鉴权) |

---

## 使用示例

### OpenAI 格式 - 基础对话

```bash
curl http://127.0.0.1:9090/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer your-proxy-api-key" \
  -d '{
    "model": "gpt-4",
    "messages": [{"role": "user", "content": "你好,请介绍一下你自己"}],
    "max_tokens": 200
  }'
```

### OpenAI 格式 - 流式输出

```bash
curl -N http://127.0.0.1:9090/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer your-proxy-api-key" \
  -d '{
    "model": "gpt-4",
    "messages": [{"role": "user", "content": "从1数到10"}],
    "stream": true
  }'
```

### OpenAI 格式 - Tool Calling

```bash
# 第一步:模型返回 tool_calls
curl http://127.0.0.1:9090/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer your-proxy-api-key" \
  -d '{
    "model": "gpt-4",
    "messages": [{"role": "user", "content": "北京今天天气怎么样?"}],
    "tools": [{
      "type": "function",
      "function": {
        "name": "get_weather",
        "description": "获取指定城市的天气",
        "parameters": {
          "type": "object",
          "properties": {
            "city": {"type": "string", "description": "城市名"}
          },
          "required": ["city"]
        }
      }
    }],
    "tool_choice": "auto"
  }'

# 第二步:将工具结果发回,获得自然语言回复
curl http://127.0.0.1:9090/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer your-proxy-api-key" \
  -d '{
    "model": "gpt-4",
    "messages": [
      {"role": "user", "content": "北京今天天气怎么样?"},
      {"role": "assistant", "content": null, "tool_calls": [{"id": "call_abc", "type": "function", "function": {"name": "get_weather", "arguments": "{\"city\":\"北京\"}"}}]},
      {"role": "tool", "tool_call_id": "call_abc", "content": "{\"temperature\": 22, \"condition\": \"晴\"}"}
    ],
    "tools": [{"type": "function", "function": {"name": "get_weather", "description": "获取天气", "parameters": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}}}]
  }'
```

### Anthropic 格式

```bash
curl http://127.0.0.1:9090/anthropic/v1/messages \
  -H "Content-Type: application/json" \
  -H "x-api-key: your-proxy-api-key" \
  -H "anthropic-version: 2023-06-01" \
  -d '{
    "model": "claude-3-opus-20240229",
    "messages": [{"role": "user", "content": "2+2等于多少?"}],
    "max_tokens": 100
  }'
```

---

## 配置文件

默认读取 `config.json`,支持 JSON 格式.CLI 参数会覆盖配置文件中的值.

```json
{
  "proxy_api_key": "your-proxy-secret-key",
  "api_keys": [
    "sk-第一个上游Key",
    "sk-第二个上游Key"
  ],
  "openai_base_url": "https://api.openai.com/v1",
  "anthropic_base_url": "https://api.anthropic.com"
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `proxy_api_key` | `string` | 代理访问鉴权 Key,为空时不鉴权 |
| `api_keys` | `string[]` | 上游 API Key 列表,至少 1 个 |
| `openai_base_url` | `string` | OpenAI 兼容格式的上游地址(可选,但未配置时无法使用 `/v1/*` 端点) |
| `anthropic_base_url` | `string` | Anthropic 兼容格式的上游地址(可选,但未配置时无法使用 `/anthropic/*` 端点) |

其他配置通过 CLI 参数设置:
- `-addr`: 监听地址(默认 `0.0.0.0:9090`)
- `-sticky`: 同一 Key 连续使用次数上限(默认 `3`)
- `-audit`: 审计日志目录(默认 `audit_logs`)

### 降级启动配置示例

**只启用 OpenAI 端点:**

```json
{
  "proxy_api_key": "proxy-secret",
  "api_keys": ["sk-upstream-key-1", "sk-upstream-key-2"],
  "openai_base_url": "https://api.openai.com/v1"
}
```

**只启用 Anthropic 端点:**

```json
{
  "proxy_api_key": "proxy-secret",
  "api_keys": ["sk-ant-upstream-key-1"],
  "anthropic_base_url": "https://api.anthropic.com"
}
```

---

## 架构设计

### 项目结构

```
go_impl/
├── main.go          # CLI 入口,子命令分发
├── config.go        # 配置管理(JSON 文件读写,线程安全访问)
├── pool.go          # Key 池 - Sticky Round-Robin 轮询 + 退避机制
├── proxy.go         # HTTP 代理 - 格式检测,请求转发,流式响应
├── audit.go         # 审计日志 - JSONL 格式,查询过滤,自动轮转
├── go.mod           # Go 模块定义
└── README.md        # 本文档
```

### 请求处理流程

```
客户端请求
    │
    ▼
┌─────────────────────────┐
│  鉴权检查 (authenticate) │
│  检查 proxy_api_key      │
└───────────┬─────────────┘
            │
            ▼
┌─────────────────────────┐
│  格式检测 (detectFormat) │
│  /v1/* → OpenAI         │
│  /anthropic/* → Anthropic│
│  检查对应 base_url 是否配置│
└───────────┬─────────────┘
            │
            ▼
┌─────────────────────────┐
│  Key 池选择 (pool.Next)  │
│  Sticky Round-Robin:    │
│  连续 N 次后切换 Key     │
└───────────┬─────────────┘
            │
            ▼
┌─────────────────────────┐
│  注入 API Key           │
│  OpenAI: Authorization  │
│  Anthropic: x-api-key   │
└───────────┬─────────────┘
            │
            ▼

┌─────────────────────────┐
│  转发到上游服务          │
│  流式回传响应            │
└───────────┬─────────────┘
            │
            ▼
┌─────────────────────────┐
│  记录审计日志            │
│  成功: 降低 backoff      │
│  失败: 提升 backoff      │
└─────────────────────────┘
```

### Key 轮询策略 - Sticky Round-Robin

与简单的 `counter % N` 取模不同,MiniRoute 采用与 MiniRoute 一致的 **Sticky Round-Robin** 策略:

1. **粘性阶段**:当前 Key 连续使用次数 < `sticky_limit` 时,继续使用该 Key
2. **轮换阶段**:达到上限后,切换到 **最久未使用(LRU)** 的活跃 Key
3. **退避优先**:优先选择 backoff 等级更低的 Key
4. **回退模式**:请求失败后排除当前 Key,强制切换

轮换示例(`sticky_limit=3`,2 个 Key):

```
请求 1-3:  Key A, Key A, Key A    ← 粘性:连续 3 次
请求 4-6:  Key B, Key B, Key B    ← 轮换:切换到 LRU 的 Key B
请求 7-9:  Key A, Key A, Key A    ← 轮换:切换回 Key A
请求 10-12: Key B, Key B, Key B   ← 持续交替...
```

### 退避机制

| 事件 | 效果 |
|------|------|
| 请求成功 | backoff 等级 -1(最低 0) |
| HTTP 429/5xx | backoff 等级 +1(最高 5) |
| 网络错误 | backoff 等级 +1(最高 5) |

退避时间按指数增长:`2^level` 秒(2s → 4s → 8s → 16s → 32s).

处于退避中的 Key 不会被选择,直到退避时间结束.

### 审计日志格式

日志使用 **JSONL**(JSON Lines)格式存储,每行一条记录:

```jsonl
{"id":1,"timestamp":"2026-04-09T16:13:14.123Z","action":"server.start","actor":"system","details":{"addr":"127.0.0.1:9090","key_count":2,"sticky_limit":3}}
{"id":2,"timestamp":"2026-04-09T16:13:20.456Z","action":"proxy.openai","actor":"system","key_used":"sk-qW...w0L0","key_index":0,"model":"gpt-4","duration":"3.926s","status":"success"}
{"id":3,"timestamp":"2026-04-09T16:13:42.789Z","action":"proxy.openai","actor":"system","key_used":"sk-9F...sb_4","key_index":1,"model":"gpt-4","duration":"5.123s","status":"error","error":"HTTP 429"}
```

| 字段 | 说明 |
|------|------|
| `id` | 自增 ID |
| `timestamp` | UTC 时间戳(RFC 3339 Nano) |
| `action` | 操作类型:`server.start`,`proxy.openai`,`proxy.anthropic` |
| `actor` | 操作者(默认 `system`) |
| `key_used` | 使用的 Key(脱敏:仅显示前 6 位和后 4 位) |
| `key_index` | Key 在池中的索引 |
| `model` | 使用的模型 |
| `duration` | 请求耗时 |
| `status` | 结果状态:`success` 或 `error` |
| `error` | 错误信息(仅失败时出现) |

日志文件按日期自动轮转,每天一个文件.

---

---

## 安全说明

- **Key 脱敏**:日志中仅记录 Key 前 6 位和后 4 位(如 `sk-qWe...w0L0`)
- **内部哈希**:Key 池内部使用 SHA-256 哈希匹配,不直接比较明文
- **鉴权保护**:管理端点(如 `/stats`)需要有效的 `proxy_api_key`
- **审计容错**:审计日志写入失败不会中断正常请求处理

---

## 兼容性说明

本代理理论上支持任何兼容以下端点的服务:

- **OpenAI 格式**:`/v1/chat/completions` 等 OpenAI API 兼容端点
- **Anthropic 格式**:`/v1/messages` 等 Anthropic API 兼容端点
