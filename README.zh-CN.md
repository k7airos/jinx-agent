# jinx-agent

[English](README.md) | 简体中文

轻量级、默认严格只读（v1 Read-Only）的 Go 语言认知执行器，为 [JINX](https://github.com/k7airos/jinx) 提供面向 **微信群自动运营、各类论坛与自媒体平台** 的核心处理能力：直连无状态模型网关、声明式 Skill 加载、受控只读联网（原生输出 `WebEvidence`）以及可插拔长期记忆（`none` / `file` / `hindsight`）。

## 核心使用场景

`jinx-agent` 运行在 JINX 的多平台采集器与发信准入门禁之后，优先服务于 **微信群自动运营、技术/垂直论坛（如 V2EX）以及自媒体/内容平台（如 B 站评论区）**，聚焦三类高频任务：

1. **记录高价值信息**：借助可插拔长期记忆（如 Hindsight）按群/频道隔离沉淀高价值讨论、社区背景与稳定偏好，过滤灌水闲聊与噪声。
2. **精准回复用户**：结合声明式 Skill 与可验证的只读联网检索（`web_search` / `web_fetch` 原生输出 `WebEvidence`），低延迟回复用户提问、产品 FAQ 与评论互动；不需要插话时保持静默（`NONE`）。
3. **记录需求与 Bug 线索**：在嘈杂群聊与评论中识别真实的用户反馈、功能需求与故障线索，补问最少必要复现信息；真正的工单/提醒事项写入交由 JINX 宿主策略或独立外部接口/MCP 受控完成，使 `jinx-agent` v1 自身保持严格只读，防止公开评论区的提示词注入直接触发写副作用。

## 架构概览

```text
+------------------+    POST /v1/execute     +---------------------------------------+
|  JINX Dispatcher | ----------------------> |              jinx-agent               |
|  (backends.json) | <---------------------- |  Loopback HTTP (127.0.0.1:18100)      |
+------------------+   reply + WebEvidence   |                                       |
                                             |  +---------------------------------+  |
                                             |  | 有界只读工具循环                |  |
                                             |  |  - web_search (DuckDuckGo)      |  |
                                             |  |  - web_fetch (SSRF 防护)        |  |
                                             |  |  - readOnlyMCP (白名单只读)     |  |
                                             |  +---------------------------------+  |
                                             |  +----------------+ +--------------+  |
                                             |  | 声明式 Skill   | | 可插拔记忆层 |  |
                                             |  | 加载器         | | none /       |  |
                                             |  |                | | Hindsight    |  |
                                             |  +----------------+ +--------------+  |
                                             +-------------------+-------------------+
                                                                 |
                                              OpenAI-compatible  | /v1/chat/completions
                                                                 v
                                             +---------------------------------------+
                                             |   Magpie（内置默认示例网关）          |
                                             |   http://127.0.0.1:3425               |
                                             +---------------------------------------+
```

## 与重型外部 Agent 运行时对比

| 维度 | `jinx-agent` | 重型外部 Agent 运行时 |
| --- | --- | --- |
| **依赖与内存占用** | 零第三方 Go 依赖（纯标准库），单二进制分发，低内存常驻 | 庞大 Node/Python 依赖树，数百个外部包，常驻内存开销高 |
| **安全隔离** | v1 严格只读边界：无 Shell、无写文件、无发信工具；外部 MCP 须同时满足白名单且声明 `readOnlyHint: true` | 默认开放宿主机 Shell / 文件系统权限，攻击面更大 |
| **网关与容灾回退** | 原生围绕开源 **Magpie** 路由组（`group/cheap-first`）设计，自动多上游回退，无状态直连 `/v1/chat/completions` | 强耦合单一厂商 SDK 或重型有状态会话封装 |
| **联网核验（`WebEvidence`）** | `web_search` 与带 SSRF 防护的 `web_fetch` 原生输出结构化 `WebEvidence`，直连 JINX `model_currency` 核验 | 仅返回非结构化文本片段，依赖脆弱的后处理解析 |
| **长期记忆** | 默认 `none` 零开销；可选零常驻服务的 `file` Markdown 记忆读取器或 `hindsight` REST 适配器，按 `containerId` 隔离，热路径 fail-open | 强制内置向量库或绑定云端记忆服务 |

## 快速开始（搭配 Magpie）

`configs/agent.example.json` 唯一内置的示例 LLM 网关为开源 **Magpie**（`http://127.0.0.1:3425`、`apiKeyEnv: "MAGPIE_API_KEY"`、`defaultModel: "group/cheap-first"`），默认记忆模式为 `memory.provider: "none"`。

1. 启动本地 Magpie 网关（监听 `127.0.0.1:3425`）并导出 API Key：

```sh
export MAGPIE_API_KEY="your-magpie-api-key"
```

2. 校验示例配置：

```sh
# Linux / 通用环境
go run ./cmd/jinx-agent -check-config -config ./configs/agent.example.json

# macOS（-ldflags=-linkmode=external 仅用于 macOS，避免新版 Xcode 链接器问题）
go run -ldflags=-linkmode=external ./cmd/jinx-agent -check-config -config ./configs/agent.example.json
```

3. 构建并启动（`Makefile` 会自动按操作系统处理链接参数）：

```sh
make build
./bin/jinx-agent -version
./bin/jinx-agent -config ./configs/agent.example.json
```

默认监听回环地址 `127.0.0.1:18100`。

## HTTP 接口（仅绑定 Loopback）

- `GET /health`：返回服务健康状态、协议版本、`readOnly` 标记、已注册只读工具、Skill 数量与记忆层健康状态。
- `GET /v1/catalog`：返回脱敏后的模型目录、Skill 摘要、只读工具目录与当前记忆后端（绝不暴露本机路径与密钥）。
- `POST /v1/execute`：执行单轮推理与有界只读工具循环（最多 `tools.maxSteps` 轮，硬上限 `5`），返回模型回复及结构化 `WebEvidence`。

## 与 JINX `backends.json` 对接示例

在 JINX 的 `backends.json` 中添加一条 `jinx_agent` 后端配置：

```json
{
  "id": "local-jinx-agent",
  "kind": "jinx_agent",
  "models": [
    { "id": "group/cheap-first", "label": "Magpie Cheap-First Group" }
  ],
  "jinxAgent": {
    "url": "http://127.0.0.1:18100",
    "allowWebSearch": true,
    "allowWebFetch": true,
    "memoryMode": "none",
    "maxToolSteps": 3
  }
}
```

## 可选接入长期记忆（`file` / `hindsight`）

`jinx-agent` 默认采用 `memory.provider: "none"` 零开销运行。

### 文件记忆（`provider: "file"`，零常驻向量/模型服务）

如需直接读取由外部定时摘要插件（如 `jinx-memory-summarizer`）生成的有界 Markdown 记忆文件：

1. 参考 [`configs/agent.file-memory.example.json`](configs/agent.file-memory.example.json)，将 `memory.file.dir` 配置为记忆根目录的绝对路径（目录 `0700`、文件 `0600`）。
2. 按容器读取 `<dir>/<sanitizedContainerID>/layer2/daily/YYYY-MM-DD.md`（按日期倒序最多 `windowDays` 天，默认 `7`）与最新 `layer2/archive/weekly-YYYY-Www.md`，在 `maxItems`（默认 `8`）和 `maxRunes`（默认 `2400`）预算内结合轻量词频/汉字二元组 IDF 召回相关条目。
3. 自动拒绝符号链接及组/其他用户可读文件（`perm & 0077 != 0`）；新群目录缺失时 fail-open 返回空结果，`RetainAsync` 为空操作。

### Hindsight 长期记忆（`provider: "hindsight"`）

如需启用 [Hindsight](https://github.com/vectorize-io/hindsight) 长期记忆：

1. 启动本地 Hindsight 服务（默认 `http://127.0.0.1:8888`）。
2. 若在 Hindsight 侧配置自定义 OpenAI-compatible Embedding 端点，注意环境变量名需要包含 `_OPENAI_` 段（例如 `HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL`）。
3. 复制 `configs/agent.example.json` 为本地 `configs/agent.json`（已被 `.gitignore` 忽略），将 `memory.provider` 设为 `"hindsight"` 并配置所需 `defaultMode`。

记忆库按 `containerId` 隔离 `bank_id`（`bankPrefix` + 容器 ID）；热路径召回受 `recallTimeoutMs` 严格超时保护（fail-open），冷路径写入异步攒批落盘。

## 安全边界

- **v1 严格只读**：不内置 Shell 执行、文件写入或外发消息工具。
- **默认回环监听**：默认仅绑定 `127.0.0.1:18100`，可通过 `server.authTokenEnv` 启用 Bearer Token 鉴权。
- **SSRF 防护 `web_fetch`**：拦截回环、链路本地与私网地址，限制最大响应字节（`maxBytes`）与摘要长度（`maxExcerptRunes`）。
- **白名单只读 MCP**：外部 MCP 工具必须同时处于配置白名单且声明 `readOnlyHint: true` 才会被注册。
- **脱敏自省接口**：`/v1/catalog` 与 `/health` 不暴露本机目录路径和密钥值。

## 开发验证与版本管理

```sh
make version
make check
make race
```

版本与发布由 Google [`release-please`](https://github.com/googleapis/release-please) 自动管理（`.github/workflows/release-please.yml`、`release-please-config.json`、`.release-please-manifest.json`），自动保持 `VERSION`、`CHANGELOG.md` 与 `internal/version/version.go` 同步。

## 开源协议

本项目基于 [Apache License 2.0](LICENSE) 开源。第三方声明详见 [NOTICE](NOTICE)（`jinx-agent` 零第三方 Go 模块依赖）。
