# 分片 028：`RunActor("<run_id>")` 调度桥、`nib/client` 任务提交与 3 步终态确认闭环

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、III、IV、V）与 [docs/architecture-contract.md](../architecture-contract.md)（§1、§2.1、§2.2、§3、§5.3）。
> **所属阶段**：Stage 4（Dapr 宿主装配与双模式 `nib` 调度闭环 · 第 4 片）
> **前置依赖**：Stage 1（`008`、`010`）、Stage 2（`014`、`015`）、Stage 3（`017`、`023`）、Stage 4（`025`、`027`）
> **工作量预算**：`C=4 (RunActor/NibTaskClient 薄接口契约 / r42.research.v1 与 r42.s3_folder.v1 TaskSpec 构造及双门禁 host sandbox 校验 / 3 步 AckTaskTerminal 确认与崩溃补确认及 7 天 RESULT_UNKNOWN 边界 / applyeval 驱动的 DAG 派发、pendingSubmit 幂等重试与局部故障隔离循环), B=3 (internal/actor/gen/run 10-RPC + nib/client Task RPC + internal/applyeval), L=0 (纯新增 internal/controlplane/runsvc 包，零存量业务包改写), S=4 (先写 RunActor 再更新内存与 AckTaskTerminal 的三步原子序 / fail_fast 收口与 pendingSubmit 5xx-408-429 幂等重提 / 双门禁 --allow-host-sandbox 集群 Fail-Closed / (Gen,Attempt) 过期回执与 7 天 RESULT_UNKNOWN 防死锁), G=0 (纯内存 MemHarness + 桩 NibTaskClient + 真实 applyeval 确定性验证，无 specgen/TLA+ 变更与真实 daprd) => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在新建包 **`internal/controlplane/runsvc/`** 中落地 `RunActor("<run_id>")` 与上游 `github.com/lonegunmanb/sofa/nib/client` 之间的核心任务调度桥，串联 `applyeval`（`015`）与 `operatorsvc`/`journalsvc`（`027`），实现静态/延迟静态 `research` 与 `s3_folder` 的 DAG 就绪派发、3 步 `AckTaskTerminal` 终态确认、局部故障隔离/`fail_fast` 与双模式 host sandbox 安全门禁（`Pause`/`Resume`/`Rerun`/`Fork`/`Diverge` 控制面扩展、`for_each` 动态物化与 `RunStore` 拓扑同步留给分片 `029`）：
  1. **接口契约与哨兵错误（`internal/controlplane/runsvc/interfaces.go`）**：
     - `RunActorClient`：与 `*run.RunActor`（`internal/actor/gen/run`）1:1 对齐的 10-RPC 薄接口（`InitRun`、`DispatchNode`、`TaskTerminal`、`AckNodeTerminal`、`PauseRun`、`SettlePause`、`ResumeRun`、`RerunNode`、`FinishRun`、`GetRunState`）；
     - `NibTaskClient`：与 `*nibclient.Client` 签名 1:1 对齐的 5-RPC 薄接口（`SubmitTask`、`GetTask`、`WaitTask`、`AckTaskTerminal`、`CancelTask`）；
     - `StatusReporter`（1 方法接口 `ReportRunStatus(ctx, runID, state string, rev int) (*operator.ReportRunStatusAck, error)`，`*operatorsvc.Service` 天然满足）与 `JournalSink`（复用 `operatorsvc.JournalSink`）；
     - 冻结哨兵错误：`ErrHostSandboxDenied`、`ErrNilDependency`、`ErrPlanRequired`、`ErrUnsupportedNodeKind`、`ErrInvalidReceipt`。
  2. **`TaskSpec` 构造、Payload 契约与双门禁 `--allow-host-sandbox`（`internal/controlplane/runsvc/spec_builder.go`）**：
     - **品牌、确定性标识与 `RunRef`**：
       - `OwnerRef` 固定填充 `model.OwnerRef{Namespace: brand.DefaultR42().AppName, Kind: "run", ID: runID, SubID: nodeAddr, CorrelationID: fmt.Sprintf("gen=%d,attempt=%d", gen, attempt)}`（`Namespace == "r42"`）；
       - `nibGeneration := uint64(gen + 1)`（严格 `>= 1`，与 `nib/client.GetTask` 非零 generation 语义对齐，且 `RunActor` 每次 `RerunNode` 必递增 `gen` 保证全局唯一）；
       - `TaskID := model.TaskID(owner, nibGeneration)`；填充 `spec.Run = &model.RunRef{RunID: runID, Service: brand.DefaultR42().AppName}` 与 `spec.DisplayName = nodeAddr`；返回前必须通过 `spec.Validate()`；
     - **冻结 JSON Payload 契约（对齐分片 `018`、`023`）**：
       - `UpstreamBlobInput{UpstreamAddr string, BlobKey string, ExpectedSHA256 string, LogicalPath string}`（从上游已采纳的 `RuntimeSnapshot` 条目提取 `BlobRef` 与 `ContentSHA256`，并同步写入 `spec.Inputs []model.ArtifactRef`）；
       - `ResearchTaskPayload{RunID string, NodeAddr string, Plan modulespec.ResearchPlan, UpstreamInputs []UpstreamBlobInput}`：由 `BuildResearchTaskSpec` 构造，`Executor = "r42.research.v1"`、`TaskKind = "research"`、`RequeueOnWorkerLoss = ptr(true)`、`SecretRefs []model.SecretRef`（**严格零明文**：仅传 `model.SecretRef{Name, Source, Scope}`，严禁在 `Payload` 内联任何密钥值）；
       - `S3FolderTaskPayload{RunID string, NodeAddr string, Folder applyeval.MaterializedS3Folder, UpstreamBlobKey string, UpstreamSHA256 string}`：由 `BuildS3FolderTaskSpec` 构造，`Executor = "r42.s3_folder.v1"`、`TaskKind = "s3_folder"`，并将上游 `final-workspace` 产物加入 `spec.Inputs`；
     - **双门禁 `--allow-host-sandbox` Fail-Closed 校验（独立纯函数 `CheckHostSandboxGate(mode bootstrap.Mode, allowHostSandbox bool, sandboxRuntime string) (hostOnly bool, err error)`，在 `DispatchNode` 之前调用）**：
       - 当 `sandboxRuntime == "host"` 时：
         - **`bootstrap.ModeCluster`**：若 `!allowHostSandbox` 立即返回 `ErrHostSandboxDenied`（零状态副作用）；若 `allowHostSandbox == true` 返回 `hostOnly = true`（写入 `spec.Resources.HostOnly = true`，透传至 `nib` 调度器匹配开启 `AllowHostSandbox == true` 的 worker）；
         - **`bootstrap.ModeDev`**：自动放行并返回 `hostOnly = true`。
  3. **3 步 `AckTaskTerminal` 终态采纳、崩溃续传与 7 天 `RESULT_UNKNOWN` 边界（`internal/controlplane/runsvc/receipt.go`）**：
     - **`AdoptTerminalReceipt(ctx, runID, nodeAddr string, gen, attempt int, receipt *task.TerminalReceipt) error`**：严格执行三步零污染原子顺序：
       1. 前置校验：若 `receipt == nil || !receipt.Status.IsTerminal()` 返回 `ErrInvalidReceipt`；映射 `model.TaskStatusSucceeded → rundomain.OutcomeSucceeded`、`model.TaskStatusFailed`/`model.TaskStatusCanceled → rundomain.OutcomeFailed`（**此阶段严禁修改内存 `RuntimeSnapshot`**）；
       2. 先调用 `RunActor.TaskTerminal(ctx, run.TaskTerminalRequest{NodeID: nodeAddr, Gen: gen, Attempt: attempt, Outcome: outcome})` 持久化终态：若返回 `errors.Is(err, actorrt.ErrGuardRejected)`（陈旧 `(Gen, Attempt)` 回调），**立即返回 `nil`**（零内存修改、绝不调用 `AckTaskTerminal`）；其他错误直接返回（零内存副作用）；
       3. **仅在步骤 2 持久化成功后**：若 `outcome == rundomain.OutcomeSucceeded`，将 `receipt.ArtifactRefs`（含 `BlobKey`/`Digest`/`RelPath`）钉入内存 `applyeval.RuntimeSnapshot`；随即调用 `nibClient.AckTaskTerminal(ctx, task.AckTaskTerminalReq{TaskID: receipt.TaskID, Generation: receipt.Generation, AckedAt: nowFn().UTC()})` 释放 `nib` 侧 pin；确认 `resp.Accepted || resp.Deduped` 后调用 `RunActor.AckNodeTerminal(ctx, run.NodeActionRequest{NodeID: nodeAddr})` 清除 `AckPending`；
     - **`RecoverPendingAcks(ctx, runID string) (recovered int, err error)`**：读取 `RunActor.GetRunState`，扫描全部 `AckPending == true` 节点，按确定性 `model.TaskID(owner, uint64(rec.Gen+1))` 幂等补发 `nibClient.AckTaskTerminal` 并在 `Accepted || Deduped` 后调用 `RunActor.AckNodeTerminal`；
     - **7 天 `RESULT_UNKNOWN` 防死锁（`CheckExpiredDispatches(ctx, runID string) (expired int, err error)`）**：
       - `Dispatcher` 在内存记录 `dispatchedAt[key(runID, addr, gen, attempt)] = nowFn()`（冷启动重启缺失时回退取 `runState.CreatedAtUnix`）；
       - 对处于 `DISPATCHED` 且 `nowFn().Sub(dispatchedAt) >= time.Duration(rundomain.ResultUnknownHours)*time.Hour`（`168h`）的节点调用 `nibClient.GetTask(ctx, taskID, uint64(rec.Gen+1))`：
         - 若 `GetTask` 返回瞬时 `5xx`/网络错误，返回该错误且**绝不误杀健康任务**；
         - 若 `err == nil && resp != nil && resp.Terminal != nil`，跳过标记（交由 `AdoptTerminalReceipt` 正常采纳）；
         - 若 `GetTask` 返回 `404`（`*nibclient.APIError{StatusCode: 404}`）或 `(err == nil && (resp == nil || !resp.Found || resp.Terminal == nil))`，调用 `RunActor.TaskTerminal(..., OutcomeFailed)` + `RunActor.AckNodeTerminal`，并向 `JournalSink`（非空时）写入 `Name = "run.node.result_unknown"`、`EventID = fmt.Sprintf("run:result_unknown:%s:%s:%d:%d", runID, nodeAddr, rec.Gen, rec.Attempt)` 审计事件。
  4. **DAG 调度器主循环（`internal/controlplane/runsvc/dispatcher.go`）**：
     - **冻结 `DispatcherConfig`**：
       - `RunActor RunActorClient`（必填）、`Nib NibTaskClient`（必填）、`Plan *plan.Plan`（必填）、`Mode bootstrap.Mode`（必填，须为 `ModeDev`/`ModeCluster`）；
       - `AllowHostSandbox bool`、`LogicalRunWD string`（为空时默认 `"/runs/" + runID`）、`VarOverrides map[string]applyeval.VarOverride`、`StatusReporter StatusReporter`（可选，`nil` 跳过上报）、`Journal operatorsvc.JournalSink`（可选，`nil` 跳过审计）、`InitialStatusRev int`（`<= 0` 时默认 `1`，确保首次 `nextRev()` 返回 `2`，严格大于 `OperatorActor.AdmitRun` 写入的 `IndexRev = 1`）、`NowFn func() time.Time`（可选，默认 `time.Now`）；
       - **提交后上报失败语义**：`RunActor` 写 RPC 已提交后若 `StatusReporter.ReportRunStatus` 失败，记录 `slog.Warn` 并保持已提交状态不回滚；
     - `StartRun(ctx, runID string, failFast bool) error`：将 `Plan.Nodes` 转为 `[]run.NodeSpec` 调用 `RunActor.InitRun`（注入 `CreatedAtUnix: nowFn().Unix()`），并上报 `RUNNING`（`rev = nextRev()`）；
     - `StepOnce(ctx, runID string) (dispatched int, err error)`：
       1. 读取 `RunActor.GetRunState`；若 `Status == PAUSING` 且无 `DISPATCHED` 节点则调用 `RunActor.SettlePause` 并上报最新状态后返回；若 `Status != RUNNING`（如 `PAUSED`/终态）直接返回；
       2. **优先重提 `pendingSubmit`**：对内存表 `pendingSubmit[nodeAddr]` 中仍为 `DISPATCHED` 的节点，直接以**原 `model.TaskSpec`（同 `TaskID`/`Generation`）**重发 `nibClient.SubmitTask`（绝不再调 `DispatchNode` 递增 `Attempt`）；成功（`err == nil && resp.Accepted`）移出并记录 `dispatchedAt`；遇不可重试 4xx（`400 <= StatusCode < 500 && StatusCode != 408 && StatusCode != 429`）或 `err == nil && !resp.Accepted` 则回写 `TaskTerminal(..., OutcomeFailed)` + `AckNodeTerminal` 并移出；遇网络错/`5xx`/`408`/`429` 保留在表待下轮重试；
       3. 若 `!state.FailFastTriggered`，经 `applyeval.BuildEvalContext(Plan, snapshot)` 筛选全部上游已 `SUCCEEDED` 的 `PENDING` 节点（仅处理静态/延迟静态 `research` 与 `s3_folder`，未支持 `Kind` 返回 `ErrUnsupportedNodeKind`；`applyeval.ErrUnresolvedUpstream` 跳过等待）：
          - **严格四步派发序**：(a) 先执行 `CheckHostSandboxGate`（失败返回 `ErrHostSandboxDenied`，零副作用）；(b) 调用 `RunActor.DispatchNode` 锁定 `(ack.Gen, ack.Attempt)`；(c) 使用 `(ack.Gen, ack.Attempt)` 构造并 `Validate()` `model.TaskSpec` 后入表 `pendingSubmit[nodeAddr]`；(d) 调用 `nibClient.SubmitTask` 并按步骤 2 相同规则处理成功/可重试/不可重试结果；
       4. **收口检查（兼容局部隔离与 `fail_fast`）**：若无 `AckPending` 且无 `DISPATCHED` 节点，且满足 `(全部节点均为终态/BLOCKED || state.FailFastTriggered)`，调用 `RunActor.FinishRun`，计算根 `applyeval.EvalOutputs` 并上报终态 `SUCCEEDED`/`FAILED`。
- **严禁触碰的禁区**：
  - 严禁修改 Stage 1 冻结的 `contracts/actors/*_spec.go`、`internal/actor/gen/*/*.gen.go` 或 `verification/tla/generated/*`；
  - 严禁在本片实现 `Pause`/`Resume`/`Rerun`/`Fork`/`Diverge` 控制面扩展、`for_each` 动态物化或 `nib` `RunStore` 拓扑同步（分片 `029`）；
  - 严禁在本片实现真实 `daprd` 进程托管或 `nib/webui` 挂载（分片 `030`）；
  - 严禁导入 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}`（仅允许 `sofa/nib/...`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/controlplane/runsvc/interfaces.go` | `RunActorClient`（10-RPC）、`NibTaskClient`（5-RPC）、`StatusReporter` 接口与哨兵错误 |
| Create | `internal/controlplane/runsvc/spec_builder.go` | `ResearchTaskPayload`/`S3FolderTaskPayload` 与 `TaskSpec` 构造、双门禁 `CheckHostSandboxGate` 校验 |
| Create | `internal/controlplane/runsvc/receipt.go` | 3 步终态回执采纳与冷启动补确认（`AdoptTerminalReceipt`/`RecoverPendingAcks`）、7 天 `RESULT_UNKNOWN` 防死锁结算 |
| Create | `internal/controlplane/runsvc/dispatcher.go` | `DispatcherConfig`/`Dispatcher` 主循环、`pendingSubmit` 幂等重提与局部故障隔离/`fail_fast` 收口 |
| Create | `internal/controlplane/runsvc/dispatcher_test.go` | 联合真实 `RunActor`（`MemHarness`）+ 真实 `applyeval` + 桩 `NibTaskClient` 的单测与 5 探针对抗测试 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **核心集成单测（`internal/controlplane/runsvc/dispatcher_test.go`，挂载真实 `*run.RunActor` + `MemHarness` + 真实 `applyeval` + 桩 `NibTaskClient`）**：
   - **完整 DAG 主链路**：`research.static.a` → `research.static.b`（引用 `a.artifact`）→ `s3_folder.out`，断言 `TaskSpec` 满足 `Owner.Namespace == "r42"`、`TaskID == model.TaskID(owner, uint64(gen+1))`、`Owner.CorrelationID == "gen=0,attempt=1"`、`Run.Service == "r42"`、`spec.Validate() == nil`、`SecretRefs` 零明文、`RequeueOnWorkerLoss == true`，且 `StartRun` 首次上报 `StatusReporter` 的 `rev == 2`（严格大于 `AdmitRun` 的 `1`）；
   - **3 步确认顺序断言**：调用序列严格为 `RunActor.TaskTerminal → NibTaskClient.AckTaskTerminal → RunActor.AckNodeTerminal`，在 `AckNodeTerminal` 完成前 `RunActor.FinishRun` 拒绝结束；
   - **默认局部故障隔离 vs `fail_fast`**：`a` 失败阻断下游 `b` 但兄弟 `c` 照常派发完成；`fail_fast=true` 时 `a` 失败禁止派发 `c` 并在排空后自动触发 `FinishRun` 进入终态 `FAILED`。
2. **`TestRunDispatcher_Adversarial`（5 探针）**：
   - Probe 1（双门禁 host sandbox Fail-Closed）：`ModeCluster` + `AllowHostSandbox=false` 遇 `sandbox.runtime="host"` → 在 `DispatchNode` 与 `SubmitTask` 前返回 `ErrHostSandboxDenied`（零副作用）；开启 `AllowHostSandbox=true` 或 `ModeDev` → 放行且 `spec.Resources.HostOnly == true`；
   - Probe 2（3 步确认中途崩溃恢复）：注入 `AckTaskTerminal` 首次失败，`AckPending == true` 且 `FinishRun` 拒绝；`SimulateDeactivate()` 重建 `RunActor` 后调用 `RecoverPendingAcks` → 幂等补发 `AckTaskTerminal` 并完成 `AckNodeTerminal` 解锁 `FinishRun`；
   - Probe 3（过期 `(Gen, Attempt)` 回执零污染）：`RerunNode` 递增 `Gen` 后重放旧 `Gen=0` 的 `TerminalReceipt` → `AdoptTerminalReceipt` 在步骤 2 拦截 `ErrGuardRejected` 返回 `nil`，断言内存 `RuntimeSnapshot` 未被覆盖且**零调用** `AckTaskTerminal`；
   - Probe 4（7 天 `RESULT_UNKNOWN` 与 5xx 保护）：虚拟时钟推进 `169h` 时，若 `GetTask` 返回 `503` 断言返回错误且**不误杀节点**；返回 `404` 时结算为失败并写入确定性 `EventID` 的 `run.node.result_unknown` 审计事件；
   - Probe 5（`SubmitTask` 4xx vs 5xx/429 幂等重提）：`SubmitTask` 返回 `400` 时自动回写失败解除 `DISPATCHED` 卡死；返回 `503` / `429` 时留在 `pendingSubmit`，下一次 `StepOnce` 以完全相同的 `TaskID` 重提成功且 `Attempt` 仍为 `1`；并发测试下 `-race` 零竞争且 `goleak.VerifyNone(t)` 零泄漏。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/controlplane/runsvc/...`（CGO 可用时带 `-race`）全绿且 `goleak` 零泄漏。
2. 零 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}` 导入，零修改 Stage 1 冻结产物。
3. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
