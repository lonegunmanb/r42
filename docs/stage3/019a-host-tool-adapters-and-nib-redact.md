# 分片 019a：宿主工具适配器（`go_tool`/`external_tool`/`r42_starlark`/`document`）与 `nib/redact` 脱敏

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V）与 [docs/architecture-contract.md](../architecture-contract.md)（§1、§3.1）。
> **所属阶段**：Stage 3（`r42 nib-executor` 数据面：Harness v2、宿主工具、只读 Final QC + Triage、检查点与 S3 · 第 3 片，由原 `019` 按 `SWU <= 12` 拆分）
> **前置依赖**：分片 `018`
> **工作量预算**：`C=4 (基于 nib/redact 的三路与 8 KiB 流式脱敏 / external.Runner Env+StderrWriter 最小扩展与四类工具宿主适配 / r42_read_document 只读闭卷收口与配额守卫 / 按任务隔离的 HostToolRegistry 工厂与 BuildSessionMCPServers), B=2 (nib/harness/runtime HostToolSpec-ToolHandler-MCPServerConfig + nib/redact 边界 + internal/nibexec/research.PhaseToolRegistry 边界), L=0 (仅外科手术式触及 internal/tool/external 308 LOC < 500 + 纯新增 internal/nibexec/tools), S=4 (三路脱敏保持 errors.Is(ctx.Err) 链 / 8 KiB 跨块 maxHoldback 与 Close 尾部刷新 / r42_read_document 禁写禁网与四阶段最小权限矩阵 / 任务级 Secret 零跨任务泄漏与 gotool.Compiler 生命周期清理), G=0 (纯 Go 单元测试与五探针对抗测试，零真实容器/LLM 依赖) => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在新建包 **`internal/nibexec/tools/`** 中直接复用上游 `github.com/lonegunmanb/sofa/nib/redact` 与 `r42` 存量 `internal/tool/{gotool,external,starlarktool,document}`（仅对 `internal/tool/external/runner.go` 做最小 `Env`/`StderrWriter` 扩展），落地宿主侧工具执行适配、三路与 8 KiB 流式脱敏及任务级 `HostToolRegistry` 骨架（Collection 协议工具、Research 证据/Markdown 写工具与只读 QC `artifact_id` 投影工具在分片 `019b` 叠加）：
  1. **直接复用 `nib/redact` 的三路与流式脱敏包装器（`internal/nibexec/tools/redact.go`）**：
     - 严格基于 `github.com/lonegunmanb/sofa/nib/redact`（`redact.NewStrict(secrets)`、`redact.Placeholder` 即 `"[redacted]"`）：
       - `RedactingToolHandler(inner runtime.ToolHandler, redactor *redact.Redactor) runtime.ToolHandler`：严格匹配真实签名 `func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error)`，同步对 **`out.TextResultForLLM`**、**`out.HandlerError`** 与 Go **`err`** 执行 `redactor.ScrubStrict(...)`；对非空 `err` 返回 `redactedError` 包装（`Error()` 返回脱敏串，`Is(target)` 保留对 `context.Canceled` 与 `context.DeadlineExceeded` 的匹配且绝不暴露未脱敏原文）；
       - `NewRedactingStreamWriter(dst io.Writer, redactor *redact.Redactor) io.WriteCloser`：互斥并发安全写入器，显式传入 **`maxHoldback = redact.MaxStreamHoldbackBytes`** 调用 `redactor.ScrubStrictStreamChunk(buf, redact.MaxStreamHoldbackBytes)` 处理 8 KiB 分块边界密钥，并在 `Close()` 中以 `redactor.ScrubStrict` 刷新尾部保留缓冲。
  2. **四类宿主工具适配与四阶段最小权限矩阵（`internal/tool/external/runner.go`、`internal/nibexec/tools/adapters.go`）**：
     - **`internal/tool/external/runner.go` 最小扩展**：在 `external.Config` 仅追加可选 `Env []string`（使宿主按任务注入解析后的 `SecretRef` 凭据而不污染容器环境变量）与可选 `StderrWriter io.Writer`（接入 `NewRedactingStreamWriter` 做 8 KiB 流式脱敏）；`gotool` 与 `starlarktool` 返回缓冲字符串，统一经 `RedactingToolHandler` 脱敏；
     - **四类适配规则**：
       - `internal/tool/gotool`（`NewCompiler` + `Program.Invoke`）：JSON Schema 由 `toolspec.JSONSchema(cty.Type)` 生成；`Compiler.Close()` 绑定至任务级 `cleanup` 句柄确保临时编译目录零泄漏；
       - `internal/tool/external`（`Runner.Run`）：注入任务级 `Env` 与 `StderrWriter`；
       - `internal/tool/starlarktool`（`Runner.Run`）：纯隔离计算器 `r42_starlark`（单测可通过 `starlarktool.Evaluate` 或可注入 runner 避免 `go test` 下 `os.Executable() --internal-starlark-worker` 误触）；
       - **`r42_read_document`（`internal/tool/document` 只读闭卷收口）**：自定义受限输入 Schema，**显式剔除并硬拒绝 `output`、`use_docintel`、`endpoint`、`use_cu`、`cu_endpoint`、`cu_analyzer`、`cu_file_types`**（调用 `Runner.Invoke` 前强制清零/置 `false`，彻底封死写盘与外网云转换）；当 `!runner.Available()`（缺少 `markitdown`）时返回 `HostToolResultFailure` 清晰提示；
     - **配额守卫 `toolCallQuota`**：并发安全计数器，参数 JSON Schema 前置校验失败**不扣减配额**，超配额返回 `runtime.ToolOutput{ResultType: runtime.HostToolResultFailure, ...}, nil`；
     - **四阶段工具可见性矩阵**（`019a` 负责部分）：
       - `collection`：`go_tool`、`external_tool`、`r42_read_document`、`MCPServers`；
       - `collection_qc`：零 `go_tool`/`external_tool`/`MCPServers`（协议只读投影由 `019b` 注入）；
       - `research`：`r42_starlark`、`r42_read_document`（只读闭卷）、已声明的闭卷 `go_tool`（零 `MCPServers`）；
       - `final_qc`：仅暴露纯只读计算器 `r42_starlark`（零写工具、零 `external_tool`、零 `MCPServers`、零 shell）。
  3. **任务级 `HostToolRegistryFactory` 与 `BuildSessionMCPServers`（`internal/nibexec/tools/registry.go`）**：
     - **严禁将任务级 Secret 存放在长生命周期 `listen.go` 单例上**：定义 `NewTaskToolRegistry(secrets map[string]string, providers ...ProtocolToolProvider) (research.PhaseToolRegistry, func() error)` 工厂，每次 `Execute` 为单个任务构造独立的 `*redact.Redactor`、配额状态与 `gotool.Compiler`（任务退出时调用 `cleanup()` 释放）；
     - `BuildSessionMCPServers(phase string, plan modulespec.ResearchPlan, resolvedSecrets map[string]string) ([]runtime.MCPServerConfig, error)`：显式接收 `phase`，仅在 `phase == "collection"` 返回已解析 `[]runtime.MCPServerConfig`（其余三阶段返回空切片），严禁以 `ToolHandler` 暴露 `mcp_server`；
     - 在 `internal/nibexec/listen.go` 将 `NewTaskToolRegistry` 工厂注入默认 `ResearchExecutor`。
- **严禁触碰的禁区**：
  - 严禁导入 `internal/cli` 或 `sofa/{internal,cmd,tools,pkg}`；
  - 严禁自研脱敏器或硬编码 `"[REDACTED]"`；
  - 严禁在本片实现 Collection 协议工具、`r42_patch_markdown`、证据/引用校验或 QC `artifact_id` 投影工具（留给分片 `019b`）；
  - 严禁在 `final_qc` 暴露任何写文件工具、外网工具或 shell 工具。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `internal/tool/external/runner.go` | `external.Config` 仅追加可选 `Env []string` 与 `StderrWriter io.Writer` 透传 |
| Create | `internal/nibexec/tools/redact.go` | 基于 `nib/redact` 的 `RedactingToolHandler`（保 `ctx.Err()` 链）与 `NewRedactingStreamWriter` |
| Create | `internal/nibexec/tools/adapters.go` | 四类宿主工具适配（含 `r42_read_document` 只读闭卷收口与 `Compiler.Close()`）及 `toolCallQuota` |
| Create | `internal/nibexec/tools/registry.go` | 任务级 `HostToolRegistry` 工厂（含 `ProtocolToolProvider` 扩展点）与 `BuildSessionMCPServers` |
| Create | `internal/nibexec/tools/tools_test.go` | 覆盖三路脱敏、8 KiB 跨块密钥、`r42_read_document` 禁写禁网、`MCPServers` 阶段隔离与 5 探针对抗测试 |
| Modify | `internal/nibexec/listen.go` | 将任务级 `NewTaskToolRegistry` 工厂注入默认 `ResearchExecutor` |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **适配器与四阶段矩阵单测（`internal/nibexec/tools/tools_test.go`）**：
   - 验证四阶段可见性矩阵：`final_qc` 仅含 `r42_starlark`，零写/外网/`MCPServers`；`BuildSessionMCPServers(phase, ...)` 仅在 `collection` 返回配置，其余三阶段返回空；
   - 验证 `r42_read_document` 传入 `output: "leak.md"` 或 `use_docintel: true` 时在调用 `Runner.Invoke` 前即被硬拒绝；`!Available()` 返回 `HostToolResultFailure`；
   - 验证参数校验失败不扣配额，超配额返回 `HostToolResultFailure`；任务结束调用 `cleanup()` 删除 `gotool.Compiler` 临时目录。
2. **`TestHostToolAdapters_Adversarial`（5 探针）**：
   - Probe 1：构造 40 字节 Secret 横跨 8 KiB（`8172..8212`）分块边界写入 `NewRedactingStreamWriter`（`maxHoldback = redact.MaxStreamHoldbackBytes`）并调用 `Close()` → 100% 替换为 `redact.Placeholder`（`"[redacted]"`）且保留完整 UTF-8；
   - Probe 2：假 `ToolHandler` 在 `ToolOutput.TextResultForLLM`、`ToolOutput.HandlerError` 与 `error` 三路同时返回明文 Secret 及 `nib/redact` 支持的 Basic-Auth Base64 变体（`base64("x-access-token:"+secret)`、`base64(":"+secret)`）与 JSON 转义变体 → 三路全部脱敏零残留；
   - Probe 3：带明文 Secret 的 `fmt.Errorf("secret=%s: %w", secret, context.Canceled)` 经 `RedactingToolHandler` 包装后，`Error()` 零明文泄漏且 `errors.Is(err, context.Canceled) == true`；
   - Probe 4：`external_tool` 注入任务级 `Env` 并将 Secret 写到 `StderrWriter` → stderr 流实时脱敏且两个并发任务各自独立 Secret 互不串扰；
   - Probe 5：并发从多个 goroutine 调用 `RedactingToolHandler`、`NewRedactingStreamWriter` 与 `toolCallQuota` → 无数据竞争且 `goleak` 零泄漏。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/tool/external/... ./internal/nibexec/...` 全绿且 `goleak` 零泄漏。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`（零 `internal/cli` 或 `sofa/internal` 导入）。
