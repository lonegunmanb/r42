# 分片 018：`r42.research.v1` 执行器骨架、`nib.harness.v2` AutoMTLS、`TurnGate` 与 `ContextGovernor`

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、II、IV、V）与 [docs/architecture-contract.md](../architecture-contract.md)（§3.1、§3.2）。
> **所属阶段**：Stage 3（`r42 nib-executor` 数据面：Harness v2、宿主工具、只读 Final QC + Triage、检查点与 S3 · 第 2 片）
> **前置依赖**：分片 `005`、`011c`、`012`、`017`
> **工作量预算**：`C=3 (nib.harness.v2 插件准备与 AutoMTLS 阶段会话工厂 / ResearchPhaseGateActor 四阶段驱动与 RunGenericPhase 集成 / 尊重 sandbox.network 与装饰器 Opener 逻辑闭卷守卫), B=3 (nib/harness/{installer,runtime} + nib/session.RunGenericPhase + internal/nibexec.TaskHandler 与 internal/phasegate/gen 边界), L=0 (纯新增 internal/nibexec/research 包，零改写存量 v1 internal/copilot 或 internal/coordinator), S=4 (phase_mode=full/collection_only/research_only 路由 / 80% ContextGovernor 水位线跨会话交接 / 装饰器 PreToolUseHook 逻辑闭卷与只读配额桶 / 协作 Pause 中断与取消排空), G=0 (纯 Go 内存假 Harness/Session 集成测试，零真实容器/LLM 依赖) => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在新建包 **`internal/nibexec/research/`** 中实现 `r42.research.v1` 的核心执行循环，100% 经由外部 `nib.harness.v2` 插件协议（AutoMTLS + 零明文密钥进容器）与 `nib/session.RunGenericPhase`（`TurnGate` + Stage 12b `ContextGovernor`）驱动 Stage 1 的 `phasegate.ResearchPhaseGateActor` 四阶段状态机，并向 `internal/nibexec` 服务端注册 `r42.research.v1` 处理器：
  1. **Harness v2 按阶段会话工厂（`internal/nibexec/research/opener.go`）**：
     - 定义 `PhaseOpenRequest{Phase string, Harness harness.Spec, Provider *provider.Config, Model string, Sandbox sandbox.Spec, WorkspaceDir string}` 与 `SessionOpener` 接口：`OpenPhase(ctx context.Context, req PhaseOpenRequest) (runtime.Opener, func() error, error)`（返回该阶段专用的 `runtime.Opener` 与必调 `cleanup` 句柄，支持按阶段切换异构插件/模型并在阶段退出或 `ctx` 取消时确定性释放）；
     - 生产实现委托 `nib/harness/installer.NewInstaller().Prepare(...)` + `nib/harness/runtime` AutoMTLS 桥接（严格遵守：100% 外部 `nib.harness.v2` 插件、零 `github/copilot-sdk` 特例、**按 `req.Sandbox.Network` 原样透传，严禁在 Research/QC 阶段强行覆写 `network = "none"`**）；
     - 单测假 `runtime.Opener` 必须通过 `Capabilities(ctx)` 返回 `ProtocolVersion: 2` 且 `len(BuiltinTools) >= 1`（满足 `nib/session` `bindOpenedSessionGates` 硬门禁）。
  2. **双层逻辑闭卷守卫（`internal/nibexec/research/policy.go`）**：
     - **关键上游约束**：`nib/session.RunGenericPhase` 在 `assembleSessionConfig` 中会无条件覆写 `cfg.PreToolUseHook = gates.PreToolUse`，因此**严禁仅往 `BaseSession.PreToolUseHook` 塞回调**；必须采用两层联动机制：
       1. **层一（工具列表裁剪 + 只读模式）**：在 `BaseSession.ExcludedTools = runtime.ToolFilter{Configured: true, Names: blockedTools}` 中屏蔽越权内置工具（复用 `researchspec.CollectionBlockedBuiltinTools()` 与 `researchspec.ClosedWorldBuiltinTools()`），并在 `Collection QC` 与 `Final QC` 阶段置 `GenericPhaseConfig.ReadOnly = true`；
       2. **层二（装饰器 `runtime.Opener` 宿主硬拦截）**：在 `policy.go` 实现 `WrapClosedWorldOpener(inner runtime.Opener, blocked []string) runtime.Opener`，于 `Open(ctx, cfg)` 内（**在 `assembleSessionConfig` 之后执行**）将阶段禁用工具检查链式包装在 `cfg.PreToolUseHook`（`gates.PreToolUse`）之前：对大小写归一化后命中禁用清单的工具调用立即返回 `runtime.PreToolUseOutput{Allow: false, DenyReason: ...}`，放行调用再委托原 `cfg.PreToolUseHook`。
  3. **四阶段 `ResearchPhaseGateActor` 驱动与 `RunGenericPhase` 集成（`internal/nibexec/research/runner.go`）**：
     - 定义可插拔扩展点（本片提供默认空操作实现，由分片 `019`、`020` 注入真实实现）：
       - `PhaseToolRegistry`：`ToolsForPhase(ctx, phase, plan, workDir) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error)`（严格对齐 `nib/harness/runtime` `HostToolSpec`/`ToolHandler` 与 `GenericPhaseConfig.BuildProtocolTools` 契约）
       - `FinalQCHook`：`AfterFinalQC(ctx, plan, outcome session.PhaseOutcome) (verdict string, feedback string, err error)`（默认直接透传 `outcome` 的 `pass`/`revise` 结论）；
     - `ResearchExecutor` 实现 `nibexec.TaskHandler`（注册于 `"r42.research.v1"`），解码 `ExecutionRequest.Spec.Payload`（`ResearchTaskPayload`，含 `ResearchPlan`、工作区目录、可选 `ResumeFromPhase`），实例化 `actor := phasegate.NewResearchPhaseGateActor(...)` + `defer actor.Close()`：
       - **精确字段映射至 `nib/session.GenericPhaseConfig`**：
         - `BaseSession.ContextWindowTokens = int64(plan.Config.ContextGovernor.ContextWindow)`
         - `BaseSession.AutoCompactTokenLimit = int64(plan.Config.ContextGovernor.AutoCompactTokenLimit)`
         - `GenericPhaseConfig.ReadOnlyCallCap = plan.Config.ContextGovernor.ReadOnlyCallCap`
         - **80% 水位线交接必选接线**：显式绑定 `GenericPhaseConfig.BuildHandoffPromptWithContext`，调用 `session.BuildWatermarkHandoffPrompt(initialPrompt, gates, gates.SampleHandoffWorkspaceSnapshot(ctx), forcedLedgerHandoff)`（否则 `RotateForContextHandoff` 不会启用；只读 QC 阶段默认豁免主动排空）；
         - **协作暂停与流式事件桥接**：将 `ExecutionRequest.Pause` (`<-chan struct{}`) 以无额外 goroutine 的非阻塞 `select` 桥接至 `GenericPhaseConfig.PauseRequested func() bool`，并通过 `GenericPhaseConfig.OnEvent func(runtime.Event)` 将阶段切换（`collection`/`collection_qc`/`research`/`final_qc`）与输出事件写入 `EventEmitter`；
       - **`PhaseOutcome` → `ResearchPhaseGateActor` 转换映射（严格对齐分片 `005`）**：`OutcomePaused` → `PAUSED` 回报；`Collection` 完成 → `COLLECTION_QC`（或按 `phase_mode` 跳过）；`Collection QC` 判定 `sufficient` → `RESEARCH`（`collection_only` → `COMPLETE`），判定 `needs_more` 时在 `CollectionRounds < MaxCollectionRounds` 回到 `COLLECTION`、达到预算上限时按 `005` 降级推进（`FULL` → 携缺口进入 `RESEARCH`，`COLLECTION_ONLY` → 降级 `COMPLETE`，不判 `FAILED`）；`Research` 完成 → `FINAL_QC`；`Final QC` 经 `FinalQCHook` 判定 `pass` → `COMPLETE`、`revise` → 回到 `RESEARCH`（超 `MaxFinalQCRounds` → `FAILED(FINAL_QC_BUDGET_EXHAUSTED)`）。
- **严禁触碰的禁区**：
  - 严禁在本片实现宿主侧 `go_tool`/`external_tool`/`r42_starlark`/Unicode 证据校验工具具体实现（留给分片 `019`）；
  - 严禁在本片实现 `QCLedger` / `revise_triage` 轻量 LLM 调用（留给分片 `020`）；
  - 严禁在本片实现 `r42_request_decision`、`Interact`、`BlobStore` 检查点或 `r42.s3_folder.v1`（分属 `021`–`023`）；
  - 严禁导入存量 v1 `internal/copilot` 或 `sofa/{internal,cmd,tools,pkg}`。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/nibexec/research/opener.go` | `PhaseOpenRequest`/`SessionOpener` 接口与基于 `nib/harness/{installer,runtime}` 的按阶段异构会话工厂 |
| Create | `internal/nibexec/research/policy.go` | 四阶段 `ExcludedTools` 裁剪与 `WrapClosedWorldOpener` 装饰器 `PreToolUseHook` 逻辑闭卷拦截 |
| Create | `internal/nibexec/research/runner.go` | `ResearchExecutor`（`nibexec.TaskHandler`）与 `ResearchPhaseGateActor` + `RunGenericPhase` 四阶段驱动循环 |
| Create | `internal/nibexec/research/runner_test.go` | 覆盖 `full`/`collection_only`/`research_only`、异构阶段模型、80% 水位线交接与 5 探针对抗测试 |
| Modify | `internal/nibexec/listen.go` | 默认装配并注册 `r42.research.v1` `ResearchExecutor`（保留单测注入假 `SessionOpener` 选项） |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **四阶段驱动与异构模型单测（`internal/nibexec/research/runner_test.go`）**：
   - 使用返回 `Capabilities{ProtocolVersion: 2, BuiltinTools: [...]}` 的内存假 `runtime.Opener`，覆盖 `phase_mode = "full"`（4 阶段全通）、`"collection_only"`（仅 `collection` + `collection_qc`）、`"research_only"`（跳过采集直入 `research` + `final_qc`）；
   - 验证 `Research` 阶段与 `Final QC` 阶段配置不同 `Harness`/`ModelProvider`/`Model` 时，`SessionOpener.OpenPhase` 精确收到各自阶段的 `PhaseOpenRequest` 并在阶段退出时调用 `cleanup()`；
   - 验证 `sandbox.network = "bridge"` 在 `Closed Research` 与 `Final QC` 阶段原样透传至 `PhaseOpenRequest.Sandbox.Network`（绝不被强改写为 `"none"`）。
2. **`TestResearchExecutor_Adversarial`（5 探针）**：
   - Probe 1：在 `Closed Research` 与 `Final QC` 阶段通过假会话模拟模型发起 `web_fetch`、`bash`、`powershell`、`edit`（含大写变体 `BASH`）调用 → `WrapClosedWorldOpener` 装饰器在 `gates.PreToolUse` 之前 100% 拦截拒收；
   - Probe 2：配置 `BaseSession.ContextWindowTokens` + `AutoCompactTokenLimit` 触发 80% 水位线 → 验证 `BuildHandoffPromptWithContext` 被调用并完成跨会话交接继续推进；
   - Probe 3：在 `Collection` 与 `Research` 交界处关闭 `ExecutionRequest.Pause` → `PauseRequested()` 返回 `true` 干净中止并回报 `PAUSED`，零 goroutine 泄漏（`goleak`）；
   - Probe 4：`Final QC` 返回 `revise` → 驱动 `ResearchPhaseGateActor` 准确回退 `Closed Research` 并在超 `max_rounds` 后终态失败；
   - Probe 5：父 `ctx` 取消时正在等待假 `SessionOpener` 回合的执行立即中断并执行 `cleanup()` 与 `actor.Close()`（`goleak` 零泄漏）。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/nibexec/...` 全绿且 `goleak` 零泄漏。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`（零 `internal/copilot` 或 `sofa/internal` 导入）。
