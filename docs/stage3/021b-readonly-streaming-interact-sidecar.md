# 分片 021b：严格纯只读流式 `Interact` 问答侧车（原生 `ForkFromSessionID` 与只读快照回退）

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V）与 [docs/architecture-contract.md](../architecture-contract.md)（§4）。
> **所属阶段**：Stage 3（`r42 nib-executor` 数据面：Harness v2、宿主工具、只读 Final QC + Triage、检查点与 S3 · 第 8 片，由原 `021` 按 `SWU <= 12` 拆分）
> **前置依赖**：分片 `017`、`018`、`019b`、`021a`
> **工作量预算**：`C=2 (InteractSidecar 支持 ask-get-reset 与三频道只读流式问答 / 原生 SupportsSessionFork+ForkFromSessionID 与只读快照回退双路径), B=2 (nib/pkg/nibexecutor/v1 InteractEvent 流式边界 + nib/harness/runtime Opener.Open/ForkFromSessionID 与 OnSessionOpened 边界), L=0 (纯新增 internal/nibexec/interact/sidecar.go + 最小扩展 runner.go/listen.go，零改写存量 v1 业务包), S=3 (严格只读宿主工具裁剪+非宿主分类拦截 / 原生 Fork 降级快照与 ctx.Err() 不降级 / 频道并发互斥、任务退出缓存清理与零泄漏), G=0 (纯 Go 进程内 gRPC 与假会话集成测试，零真实容器/LLM 依赖) => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在 **`internal/nibexec/interact/`** 中实现严格纯只读的流式 `Interact` 问答侧车（`collection` / `researcher` / `qc` 三频道，支持 `ask` / `get` / `reset`），让人类或外部 Agent 在不干扰主执行循环的前提下实时追问当前研究进展与证据依据：
  1. **活跃会话只读快照与生命周期清理（`internal/nibexec/research/runner.go`）**：
     - 在 `ResearchExecutor` 中为每个活跃任务维护并发安全快照 `ActiveInteractionSnapshot{LeaseID string, Phase string, SessionID string, Caps runtime.Capabilities, Opener runtime.Opener, BaseSession runtime.SessionConfig, AuthSet *tools.AuthorizedArtifactSet, ProgressSummary func() string, Scrub func(string) string}`（`BaseSession` 携带 `Model`、`Provider`/`LLMProxy`、`WorkingDirectory`、`SessionStoreDirectory`、`HarnessEnv`、`HarnessOptionsJSON`、`HostToolNamespace`）；
     - 每次阶段切换（`collection`→`collection_qc`→`research`→`final_qc`）时先将 `SessionID` 归零，再在每次 `GenericPhaseConfig.OnSessionOpened(sessionID, caps)`（含初始打开、恢复重连与 80% 水位线轮换）覆盖更新 `(SessionID, Caps)`；任务退出时原子注销快照并通知 `InteractSidecar.PurgeTask(taskID)` 清理全部 `(task_id, *)` 历史缓存（防长驻进程内存泄漏）。
  2. **严格纯只读流式 `InteractSidecar`（`internal/nibexec/interact/sidecar.go`）**：
     - **前置 gRPC 校验（流启动前直接返回 gRPC 状态码）**：`task_id` / `lease_id` / `channel` / `method` 缺失、非白名单频道（`collection`/`researcher`/`qc`）、非白名单方法（`ask`/`get`/`reset`）或畸形 `PayloadJson` 返回 `codes.InvalidArgument`；未命中活跃任务或 `LeaseID` 失配返回 `codes.FailedPrecondition`；
     - **每 `(task_id, channel)` 并发互斥与会话生命周期**：每 `(task_id, channel)` 配独立互斥锁串行化 `ask` / `reset`；每次 `ask` 按次打开并 `defer session.Close()`（将脱敏后的历史轮次拼入侧车上下文，绝不长期持有泄漏句柄）；
     - **三方法 JSON 线协议（每条 `InteractEvent` 必须回显 `InteractionId: req.GetInteractionId()`）**：
       - **`ask`**：解码 `{question string, caller_source session.CallerSource}`（空 `question` 返回 `codes.InvalidArgument`）；向 LLM 发送时无条件调用 `session.FormatSidecarQuestionForLLM(question, callerSource)`（内部自动仅对 MCP 来源加围栏），而持久化至 `turns` 供 `get` 返回的**永远是未加围栏的脱敏原始 `question`**；流式发射 `"delta"` / `"reasoning_delta"` / `"tool_event"`，成功结束发射唯一终态事件（`EventType: "completed"`, `Terminal: true`, `PayloadJson: {answer, mode: "fork" | "snapshot_fallback"}`，`answer` 优先取 `TurnSummary.FinalContent` 否则取累积 delta）；流启动后的运行时/LLM 异常发射唯一终态事件（`EventType: "failed"`, `Terminal: true`, `ErrorCode`, `ErrorMessage`，经 `Scrub` 脱敏）；
       - **`get`**：返回单条 `completed` (`Terminal: true`)，`PayloadJson: {channel, turns: [{question, answer, mode}]}`；
       - **`reset`**：清空 `(task_id, channel)` 历史轮次并返回单条 `completed` (`Terminal: true`)，`PayloadJson: {channel, reset: true}`；
     - **原生 `ForkFromSessionID` 与只读快照回退双路径**：
       - 仅当频道与当前阶段匹配（`collection`↔`collection`、`researcher`↔`research`、`qc`↔`collection_qc`/`final_qc`）、`snap.SessionID != ""` 且 `snap.Caps.SupportsSessionFork == true` 时，基于 `snap.BaseSession` 克隆构造 `SessionConfig{ForkFromSessionID: snap.SessionID, ResumeSessionID: ""}` 打开原生只读派生会话；
       - **取消绝不降级**：`Fork` 打开期间若 `ctx.Err() != nil` 立即中止报错，绝不回退快照；仅在频道-阶段不匹配、`!Caps.SupportsSessionFork`、或 `errors.As(err, &hErr)` 命中 `runtime.ErrorCategoryUnsupportedCapability` / `runtime.ErrorCategorySessionNotFound` 时回退到只读快照侧车（注入 `snap.ProgressSummary()` 摘要）；
     - **双层严格纯只读不变量（`fork` 与 `snapshot_fallback` 双路径强制生效）**：
       1. **宿主工具与 MCP 裁剪**：侧车 `SessionConfig` 的 `HostTools`/`ToolHandlers` **仅挂载 `019b` 的不透明 `artifact_id` 只读投影工具**（零 `r42_write_markdown`、`r42_patch_markdown`、`r42_request_decision`、`r42_pause`），且 `MCPServers = nil`；
       2. **严格只读 `PreToolUseHook` + `ExcludedTools`**：拒绝一切非宿主工具中 `Category ∈ {ToolCategoryWrite, ToolCategoryExec, ToolCategoryUnspecified}` 以及所有写/shell/联网内置工具，确保**绝不修改主会话历史、工作区文件或 `ResearchPhaseGateActor` 状态**；
     - 所有 `InteractEvent` 文本与错误均经 `snap.Scrub`（`redactor.ScrubStrict` → `redact.Placeholder` 即 `"[redacted]"`）脱敏。
  3. **执行器注册（`internal/nibexec/listen.go`）**：
     - 将 `InteractSidecar` 注册至默认 `nibexec` gRPC 服务端。
- **严禁触碰的禁区**：
  - 严禁调用不存在的 `runtime.Session.Fork` 或在 `runtime.SessionConfig` 上假造 `ReadOnly` 字段；
  - 严禁允许 `Interact` 写入工作区、推进状态机、修改主会话历史或触发新采集/返工；
  - 严禁在本片实现 `BlobStore` 检查点（留给分片 `022`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/nibexec/interact/sidecar.go` | `InteractSidecar` 三方法流式调度与原生 `ForkFromSessionID`/只读快照双路径实现 |
| Create | `internal/nibexec/interact/sidecar_test.go` | 覆盖 `ask`/`get`/`reset`、`Fork`/回退、任务退出缓存清理与 5 探针对抗测试 |
| Modify | `internal/nibexec/research/runner.go` | 经 `OnSessionOpened` 维护 `ActiveInteractionSnapshot`（含阶段切换重置与退出 `PurgeTask`） |
| Modify | `internal/nibexec/listen.go` | 向默认 gRPC 服务端注册 `InteractSidecar` |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **三方法与双路径单测（`internal/nibexec/interact/sidecar_test.go`）**：
   - `SupportsSessionFork == true` 且频道匹配时验证 `Opener.Open` 携带 `BaseSession` 配置、`ForkFromSessionID == snap.SessionID`、`ResumeSessionID == ""`，每条事件回显 `InteractionId`，终态回报 `mode: "fork"`；
   - `SupportsSessionFork == false`、原生 Fork 返回 `ErrorCategoryUnsupportedCapability`/`ErrorCategorySessionNotFound`、或活跃阶段为 `collection` 而请求 `channel == "qc"` 时回退只读快照侧车并注入 `ProgressSummary()`，回报 `mode: "snapshot_fallback"`；
   - 验证 `ask` → `get` 返回原始未加围栏 `{question, answer, mode}` → `reset` 清空 → `PurgeTask` 清除任务全部频道缓存。
2. **`TestInteractSidecar_Adversarial`（5 探针）**：
   - Probe 1：双路径下验证 `HostTools`/`ToolHandlers` 不含 `r42_write_markdown`/`r42_patch_markdown`/`r42_request_decision` 且 `MCPServers == nil`，模拟非宿主 `ToolCategoryWrite`/`ToolCategoryExec`/`bash` 调用 → 100% 被只读 `PreToolUseHook` 拒绝，主会话与工作区零变更；
   - Probe 2：非法频道/方法/空 `question` 返回 `codes.InvalidArgument`，失配 `LeaseID` 返回 `codes.FailedPrecondition`；流中 LLM 报错发射单条脱敏 `EventType: "failed", Terminal: true`；
   - Probe 3：`ask` 携带 `caller_source.Kind == "mcp"` → LLM 收到经 `FormatSidecarQuestionForLLM` 围栏的文本，而 `get` 返回未加围栏的脱敏原始 `question`；
   - Probe 4：侧车流式 delta 与错误文本命中 Secret 明文 → 经 `redactor.ScrubStrict` 替换为 `redact.Placeholder`（`"[redacted]"`）；
   - Probe 5：`Fork` 打开或流式问答期间取消父执行 `ctx` → **绝不回退 `snapshot_fallback`**，立即中止并关闭会话句柄，零 goroutine 泄漏（`goleak`）。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/nibexec/...` 全绿且 `goleak` 零泄漏。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
