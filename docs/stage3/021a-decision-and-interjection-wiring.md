# 分片 021a：会话内 `r42_request_decision` 与 `RuntimeService.DrainDecisions` 纠偏干预

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V）与 [docs/architecture-contract.md](../architecture-contract.md)（§3.1、§4）。
> **所属阶段**：Stage 3（`r42 nib-executor` 数据面：Harness v2、宿主工具、只读 Final QC + Triage、检查点与 S3 · 第 7 片，由原 `021` 按 `SWU <= 12` 拆分）
> **前置依赖**：分片 `017`、`018`、`019a`、`019b`
> **工作量预算**：`C=2 (复用 nib/session.NewRequestDecisionTool 落地 r42_request_decision 与双键 DecisionAnswerJson 恢复 / 实现 ControlHooks.DrainInterjections 对接 RuntimeService.DrainDecisions 与 SuppressHumanBoardGate 防死锁), B=2 (nib/session 协议工具与 ControlHooks 边界 + nibexecutorv1 RuntimeService.EmitEvent/DrainDecisions 与 AssignedTask.DecisionAnswerJson 边界), L=0 (纯新增 internal/nibexec/interact 包 + 最小扩展 runner.go/listen.go，零改写存量 v1 业务包), S=3 (collection/research 开放与 ToolNames.RequestDecision 豁免而 QC 禁用 / 双键 decision_id 恢复围栏与 TaskStatusWaitingHuman 释放槽位 / DrainDecisions Target 路由与幂等去重及瞬时故障 Fail-Open), G=0 (纯 Go 内存假 RuntimeService 与假会话单测，零真实容器/LLM 依赖) => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：直接复用上游 `nib/session` 原生决策与干预原语（零重复造轮子、**绝不引入 `trap` 或 `arbitrator` 顶层块**），落地会话内 `r42_request_decision` 决策暂停/双键恢复与 `RuntimeService.DrainDecisions` 实时纠偏干预（纯只读流式 `Interact` 问答侧车拆分至分片 `021b`）：
  1. **原生 `r42_request_decision` 与 `TaskStatusWaitingHuman` 收口（`internal/nibexec/interact/decision.go`）**：
     - 直接复用 `nib/session.NewRequestDecisionTool("r42_request_decision", description, gates)`（沿用上游 `DecisionRequest` 完整结构以 100% 兼容 `nib/webui` 决策卡片，`RequiresNonHostDrain: true`），**并显式设置 `GenericPhaseConfig.ToolNames.RequestDecision = "r42_request_decision"`**（确保 Gate 2 `checkpointPending` 与 Gate 2b `PauseRequested` 正确豁免该工具）；**仅在 `collection` 与 `research` 阶段注册**，`collection_qc` 与 `final_qc` 显式省略；
     - 同步将任务级 `scrub func(string) string`（绑定 `redactor.ScrubStrict`）注入 `interact` 与 `GenericPhaseConfig.Scrub`；
     - 当 `RunGenericPhase` 返回 **`session.OutcomeWaitingHuman`**（`PhaseOutcome.DecisionRequest != nil`）时：
       1. 生成确定性稳定 `decision_id = fmt.Sprintf("%s:%s:%d", taskID, phase, round)`；
       2. 调用 `req.Scrub(scrub)` 脱敏问题与选项字段，经 `RuntimeService.EmitEvent` 发射 `r42.decision.requested` 事件（载荷携带 `decision_id`、`phase` 与脱敏 `DecisionRequest`）；
       3. 通过 `EventEmitter` 发送终态 `nibexecutorv1.Outcome{Status: string(model.TaskStatusWaitingHuman), OutcomeDigest: decisionID, FinishedAtUnixNano: ...}`（使用大写 `"WAITING_HUMAN"` 满足 `model.TaskStatus.Valid()`，不假造不存在的 `Outcome` 元数据字段）立即释放 Worker 槽位。
  2. **双键 `DecisionAnswerJson` 恢复围栏（`internal/nibexec/interact/decision_answer.go`）**：
     - 冻结 `DecisionAnswer` JSON 契约：`{DecisionID string, SelectedOption string, AnswerText string, Answers map[string]string, CallerSource session.CallerSource}`（兼容 `nib/webui` 单选、自由文本与多题 `answers`）；
     - 恢复尝试从 `ResearchTaskPayload.PendingDecisionID` 读取 `expected_decision_id`（分片 `022` 将其纳入跨 Worker 检查点持久化），解码 `AssignedTask.GetDecisionAnswerJson()` 并校验 `ans.DecisionID == expected_decision_id`（空或失配直接拒收报错）；校验通过后直接调用 `session.FormatInterjectionForLLM`（带 `CallerSource` 围栏）拼入下一回合恢复 Prompt。
  3. **`ControlHooks.DrainInterjections` 与防死锁策略（`internal/nibexec/interact/interjection.go`）**：
     - 包装可选基类 `base session.ControlHooks`（默认 `session.NoopControlHooks`，保留 `OnCheckpointRequested` 与 `ValidateWorkspaceForHandoff` 委托），实现 `DrainInterjections(ctx)` 拉取宿主 **`RuntimeService.DrainDecisions`**：
       - **按 `Decision.Target` 过滤路由**：仅消费 `Target == ""` 或精确匹配当前 `phase` 的条目，**不匹配其他阶段的条目不消费也不写入去重集**（防提前吞掉后续阶段指令）；
       - **字段映射与零双重围栏**：按 `Decision.Id` 任务级幂等去重；从 `Decision.Prompt`（为空时回退 `Decision.AnswerJson`）提取原始 `Message`，结合 `SourceKind`/`SourceClientName` 归一化为 `session.CallerSource` 返回 `[]session.HumanInterjection`——**不在 `DrainInterjections` 内提前调用 `FormatInterjectionForLLM`**（避免与 `nib/session` `mergePreTurnInterjections`/`FormatInterjectionsContext` 造成双重 `<mcp_agent_guidance>` 嵌套）；
       - **瞬时 RPC 故障策略**：先检查 `ctx.Err() != nil`（命中即返回 `ctx.Err()`），其余瞬时 RPC 错误采用 **Fail-Open**（记录警告并返回 `nil, nil`，避免控制面抖动中断正常执行回合）；
     - **显式防死锁门控配置**：为全部四阶段显式设置 **`GenericPhaseConfig.SuppressHumanBoardGate = true`** 与 `InterjectionPolicy.SuppressWaitForConfirmation = true`（因本片不注册 `PostMessage`/`PauseForHuman` 看板回复工具，防止 `unrepliedHumanMessages` / `mustPauseForHuman` 永久阻断完成工具）；明确 `nib/session` `Diary` 保持原生进度日记职责，不与纠偏队列混淆。
  4. **执行器接线（`internal/nibexec/research/runner.go`、`internal/nibexec/listen.go`）**：
     - 在 `ResearchExecutor` 中接入 `ControlHooks`/`ToolNames.RequestDecision`/`SuppressHumanBoardGate` 与 `OutcomeWaitingHuman` 恢复收口；在 `listen.go` 注入 `RuntimeService` 客户端工厂。
- **严禁触碰的禁区**：
  - 严禁重新发明自定义 `r42_request_decision` 参数 Schema 或虚构 `NEEDS_DECISION` 枚举；
  - 严禁引入 `trap` 或 `arbitrator` 任何概念或 HCL 块；
  - 严禁在本片实现流式 `Interact` 问答侧车（留给分片 `021b`）或 `BlobStore` 检查点（留给分片 `022`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/nibexec/interact/decision.go` | `NewRequestDecisionTool` 包装与 `OutcomeWaitingHuman` → `TaskStatusWaitingHuman` 事件/槽位收口 |
| Create | `internal/nibexec/interact/decision_answer.go` | `DecisionAnswer` 契约解码、双键 `expected_decision_id` 围栏与恢复 Prompt 格式化 |
| Create | `internal/nibexec/interact/interjection.go` | `ControlHooks.DrainInterjections`（`Target` 过滤、`Id` 去重、委托基类与 Fail-Open） |
| Create | `internal/nibexec/interact/decision_test.go` | 覆盖 `r42_request_decision` 阶段隔离、双键围栏、`Target` 路由与 5 探针对抗测试 |
| Modify | `internal/nibexec/research/runner.go` | 接入 `ToolNames.RequestDecision`/`SuppressHumanBoardGate` 与 `OutcomeWaitingHuman` 恢复流 |
| Modify | `internal/nibexec/listen.go` | 注入 `RuntimeService` 决策/事件客户端工厂至默认 `ResearchExecutor` |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **决策与纠偏单测（`internal/nibexec/interact/decision_test.go`）**：
   - `collection`/`research` 阶段注册 `r42_request_decision` 且 `ToolNames.RequestDecision == "r42_request_decision"`，`collection_qc`/`final_qc` 阶段显式不存在；
   - 触发 `OutcomeWaitingHuman` 后验证 `DecisionRequest.Scrub` 脱敏、`RuntimeService.EmitEvent` 收到 `r42.decision.requested`（含 `decision_id`），且终态 `Outcome.Status == "WAITING_HUMAN"`；
   - `SuppressHumanBoardGate == true` 下收到纠偏消息后正常放行完成工具（不因未调 `PostMessage` 死锁）。
2. **`TestDecisionAndInterjection_Adversarial`（5 探针）**：
   - Probe 1：`AssignedTask.DecisionAnswerJson` 携带与 `PendingDecisionID` 不匹配的陈旧 `decision_id` → 显式拒收；匹配的多题 `Answers` JSON 正确注入；
   - Probe 2：`DrainDecisions` 返回 `Target: "final_qc"` 与重复 `Decision.Id` → `collection` 阶段跳过不消费 `final_qc` 指令，同阶段重复 `Id` 仅注入一次；
   - Probe 3：来自 MCP 的纠偏消息经 `nib/session` 渲染仅包含**单层** `<mcp_agent_guidance>`（验证无双重围栏）；
   - Probe 4：`DecisionRequest` 文本含任务 Secret 明文 → 经 `Scrub(redactor.ScrubStrict)` 替换为 `redact.Placeholder`（`"[redacted]"`）；
   - Probe 5：`DrainDecisions` 遇到瞬时 RPC 错误时 Fail-Open 返回 `nil, nil`；遇到 `ctx.Err() != nil` 立即传播 `context.Canceled`（`goleak` 零泄漏）。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/nibexec/...` 全绿且 `goleak` 零泄漏。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
