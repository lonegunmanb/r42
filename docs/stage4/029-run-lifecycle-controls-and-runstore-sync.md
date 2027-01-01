# 分片 029：`RunActor` 生命周期控制（`Pause`/`Resume`/`Rerun`/`Fork`/`Diverge`）与 `nib` `RunStore` 拓扑同步

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、II、III、V）与 [docs/architecture-contract.md](../architecture-contract.md)（§2.1、§2.2、§5.3）。
> **所属阶段**：Stage 4（Dapr 宿主装配与双模式 `nib` 调度闭环 · 第 5 片）
> **前置依赖**：Stage 1（`008`）、Stage 2（`015`、`016`）、Stage 4（`027`、`028`）
> **工作量预算**：`C=3 (Pause/Resume 双键 DECISION_ANSWERED 与 RerunNode 级联快照失效 / Fork 与 Diverge 上游闭环校验、产物钉住与 Kahn 拓扑序零派发快进结算 / nib RunStore 混合 DAG 拓扑同步), B=3 (nib/client PauseTask-ResumeTask-CancelTask-UpsertRun + internal/diverge + RunActorClient), L=0 (纯新增 3 文件 + dispatcher.go <30 LOC 线程安全方法扩展), S=4 (协作 PauseTask vs 立即 CancelTask 与重启安全 controlVersion / DECISION_ANSWERED 双键 DecisionID 强校验 / RerunNode 守卫失败零副作用与成功后联动清理 / Diverge 上游闭环裁剪与 SourceSnapshot 完备性 Fail-Closed 校验), G=0 (纯 Go MemHarness + 真实 internal/diverge + 桩 nib client 确定性测试，无 specgen/TLA+ 变更) => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在分片 `028` 建立的 `internal/controlplane/runsvc/` 调度桥之上，补齐单次 Run 的全生命周期交互控制（`Pause`/`Resume`/`Rerun`）、分支克隆/覆写编排（`Fork`/`Diverge`）与面向 `nib/webui` 的 `RunStore` 混合 DAG 拓扑同步：
  1. **`Dispatcher` 线程安全联动口（`internal/controlplane/runsvc/dispatcher.go` 最小增量 `< 30 LOC`）**：
     - 在 `*Dispatcher` 上新增两个并发安全公开方法供 `LifecycleController` 联动：
       - `NextStatusRev() int`：与 `Dispatcher` 内部 `StatusReporter` 共享同一原子/加锁单调递增序列（避免 `StartRun`/`Pause`/`SettlePause` 产生重复或倒退 `rev`）；
       - `InvalidateNodes(addrs []string)`：在锁保护下从内存 `RuntimeSnapshot`（`Research`/`DynamicResearch`/`S3Folders`）与 `pendingSubmit` 表中精确清除指定地址条目。
  2. **运行期生命周期控制器（`internal/controlplane/runsvc/lifecycle.go`）**：
     - 定义薄接口 `NibLifecycleClient`（4 个方法与 `*nibclient.Client` 签名 1:1 对齐：`PauseTask`、`ResumeTask`、`CancelTask`、`GetTask`）；冻结哨兵错误 `ErrDecisionIDRequired`、`ErrInvalidCloneRequest`；
     - 构造器：`NewLifecycleController(cfg LifecycleConfig) (*LifecycleController, error)`，其中 `LifecycleConfig` 包含 `RunActor RunActorClient`（必填）、`Nib NibLifecycleClient`（必填）、`Dispatcher *Dispatcher`（可选，提供时共享 `NextStatusRev()` 并联动 `InvalidateNodes`）、`StatusReporter StatusReporter`（可选；若 `Dispatcher == nil` 则使用控制器内部单调计数器，由可选 `InitialStatusRev int` 初始化，`<= 0` 默认 `1` 使首次取号为 `2`）、`Journal operatorsvc.JournalSink`（可选）、`NowFn func() time.Time`（默认 `time.Now`）；
     - **重启安全单调控制版本号**：内部 `nextControlVer(taskID string, observed uint64) uint64` 计算 `max(mem[taskID], observed) + 1` 并写回 `mem[taskID]`（避免控制面重启后发出落后于 `TaskActor` 持久化 `ControlVersion` 的旧版本）；
     - **`Pause(ctx, runID, pauseMode, reason string) (*run.PauseRunAck, error)`**：
       1. 先调用 `RunActor.PauseRun(ctx, run.PauseRunRequest{PauseMode: pauseMode})` 持久化控制态（`COOPERATIVE` 或 `IMMEDIATE`）；
       2. 读取 `RunActor.GetRunState`，遍历所有 `Status == rundomain.NodeStatusDispatched` 的在途节点，按确定性 `taskID = model.TaskID(owner, uint64(rec.Gen+1))` 下发控制信号（单节点 `404`/已终态记 `slog.Warn` 不回滚 `RunActor`）：
          - `COOPERATIVE` → `Nib.PauseTask(ctx, task.PauseTaskReq{TaskID, Generation: uint64(rec.Gen+1), ControlVersion: nextControlVer(taskID, 0), Reason: reason, Source: task.PauseSourceManual})`；
          - `IMMEDIATE` → `Nib.CancelTask(ctx, task.CancelTaskReq{TaskID, Generation: uint64(rec.Gen+1), ControlVersion: nextControlVer(taskID, 0), Reason: reason})`；
       3. 非空时经 `StatusReporter` 上报最新 `ack.RunStatus`（使用共享 `nextRev()`，失败记 `slog.Warn` 不回滚）并向 `JournalSink` 写入 `"run.pausing"` 或 `"run.paused"` 审计事件；
     - **`Resume(ctx, runID string, decisionIDs map[string]string) (*run.ResumeRunAck, error)`**：
       1. 读取 `RunActor.GetRunState`，对所有在途 `DISPATCHED` 节点调用 `Nib.GetTask(ctx, taskID, uint64(rec.Gen+1))`：若返回 `404` 记 `slog.Warn` 跳过；若返回非 `404` 错误则 **Fail-Closed 直接返回**（绝不调用 `RunActor.ResumeRun`）；若某节点处于 `model.TaskStatusDecisionAnswered` 但 `strings.TrimSpace(decisionIDs[rec.Addr]) == ""`，**在修改 `RunActor` 之前 Fail-Closed 返回 `ErrDecisionIDRequired`**；
       2. 调用 `RunActor.ResumeRun(ctx, run.ResumeRunRequest{})`；
       3. 对上述处于 `PAUSED` 或 `DECISION_ANSWERED` 的在途任务依次调用 `Nib.ResumeTask(ctx, task.ResumeTaskReq{TaskID, Generation: uint64(rec.Gen+1), ControlVersion: nextControlVer(taskID, getResp.ControlVersion), DecisionID: decisionIDs[rec.Addr], ResumedAt: nowFn().UTC(), Source: task.PauseSourceManual})`（单节点 `404`/已终态记 `slog.Warn` 不回滚 `RunActor`）；
       4. 非空时经 `StatusReporter` 上报最新 `ack.RunStatus` 并向 `JournalSink` 写入 `"run.resume_queued"`（`ack.QueuedResume == true`）或 `"run.resumed"` 审计事件；
     - **`RerunNode(ctx, runID, nodeAddr string) (*run.NodeActionAck, error)`**：
       - **Fail-Closed 顺序**：先调用 `RunActor.RerunNode(ctx, run.NodeActionRequest{NodeID: nodeAddr})`；若 `RunActor` 因 `PAUSING`/终态（`SUCCEEDED`/`FAILED`）/`FailFastTriggered`/`AckPending` 拒绝并返回错误（`actorrt.ErrGuardRejected` 或 `rundomain.Err*`），**立即返回错误，绝不清理 `Dispatcher` 缓存或写审计日志**；
       - 仅成功后，基于 `GetRunState` 中节点的 `UpstreamAddrs` 计算 `{nodeAddr} ∪ 传递下游` 并调用 `Dispatcher.InvalidateNodes(targets)`（非空时），并写入 `"run.node.rerun"` 审计事件。
  3. **`Fork` 与 `Diverge` 克隆规划及上游产物零重跑钉住（`internal/controlplane/runsvc/diverge_clone.go`）**：
     - 冻结输入输出契约：
       - `CloneRunRequest{SourceRunID string, NewRunID string, SourcePlan *plan.Plan, SourceSnapshot applyeval.RuntimeSnapshot, TargetNodeAddr string, OverrideHCL string, OverrideMode diverge.OverrideMode, FailFast bool, CreatedAtUnix int64}`（`CreatedAtUnix <= 0` 默认 `time.Now().UTC().Unix()`）；
       - `CloneRunResult{NewRunID string, UpdatedPlan *plan.Plan, RerunAddrs []string, ClonedAddrs []string, PinnedArtifacts map[string]rundomain.DivergeArtifactRef, InitialSnapshot applyeval.RuntimeSnapshot, Diagnostics []diverge.Diagnostic}`；
     - **`CloneOrDiverge(ctx context.Context, sourceActor, targetActor RunActorClient, req CloneRunRequest) (*CloneRunResult, error)`**：
       1. 校验 `SourceRunID`/`NewRunID` 非空且不相等、`SourcePlan != nil`、`sourceActor != nil`、`targetActor != nil`（否则返回 `ErrInvalidCloneRequest` / `ErrNilDependency`）；读取 `sourceActor.GetRunState`，若 `Status == UNSET` 返回 `ErrInvalidCloneRequest`；
       2. 分支计划与子图计算：
          - **Diverge（`strings.TrimSpace(req.OverrideHCL) != ""`）**：调用 `diverge.EvaluateOverride(req.SourcePlan, req.TargetNodeAddr, req.OverrideHCL, req.OverrideMode)`，报错则 Fail-Closed 返回含 `Diagnostics` 的结果（绝不触碰 `targetActor`）；随即以 `[]string{req.TargetNodeAddr}` 调用 `rundomain.PlanDivergeClone(sourceState, []string{req.TargetNodeAddr})`；
          - **局部 Fork（`OverrideHCL == "" && TargetNodeAddr != ""`）**：保持 `UpdatedPlan = req.SourcePlan`，调用 `diverge.ComputeDivergeSubgraph(req.SourcePlan, []string{req.TargetNodeAddr})` 与 `rundomain.PlanDivergeClone(sourceState, []string{req.TargetNodeAddr})`；
          - **全图 Fork（`OverrideHCL == "" && TargetNodeAddr == ""`）**：保持 `UpdatedPlan = req.SourcePlan`，**跳过 `PlanDivergeClone`**（`PinnedUpstreamArtifacts` 为空、`ClonedAddrs` 为空、`RerunAddrs` 为 `UpdatedPlan` 全图 Kahn 拓扑序）；
       3. **上游闭环裁剪与 `SourceSnapshot` 完备性 Fail-Closed 前置校验（在触碰 `targetActor` 之前）**：
          - 对候选 `PinnedUpstreamArtifacts` 按 `UpdatedPlan` 依赖边执行上游闭环裁剪：若某候选节点的任一直接上游不在 `PinnedUpstreamArtifacts` 中，则取消其钉住资格并归入 `RerunAddrs`（保证每个被钉住节点的所有上游均为 `SUCCEEDED`）；
          - 校验所有最终保留的待钉住节点在 `req.SourceSnapshot`（`Research` 或 `S3Folders`）中均存在对应产物条目，任一缺失则 **Fail-Closed 返回 `ErrInvalidCloneRequest`**（绝不半初始化 `targetActor`）；冻结 `CloneRunResult.ClonedAddrs` 为该最终已钉住集合（按 Kahn 拓扑序排列）；
       4. 在 `targetActor` 上调用 `InitRun`（注入 `CreatedAtUnix`，为 `ClonedAddrs` 置 `NodeSpec.ArtifactPinned = true`），随即按 `UpdatedPlan` 依赖边计算的 **Kahn 拓扑序**对每个 `ClonedAddr` 执行零 `nib` 派发的纯 Actor 快进结算（`DispatchNode` → `TaskTerminal(Gen: 0, Attempt: 1, Outcome: SUCCEEDED)` → `AckNodeTerminal`），使其在 `targetActor` 内直接达到 `SUCCEEDED` 且 `AckPending == false`；
       5. 深拷贝 `ClonedAddrs` 在 `SourceSnapshot` 中对应的全部指针与 map（`Artifacts`、`Result *string`、`VarOverrides`）至 `InitialSnapshot`，并置 `InitialSnapshot.RunID = req.NewRunID`、`InitialSnapshot.LogicalRunWD = "/runs/" + req.NewRunID`（对 `SourcePlan` 与 `SourceSnapshot` 零污染），返回 `CloneRunResult`。
  4. **`nib` `RunStore` 混合 DAG 拓扑同步（`internal/controlplane/runsvc/runstore_sync.go`）**：
     - 定义 2-RPC 薄接口 `NibRunStoreClient`（与 `*nibclient.Client` 签名 1:1 对齐：`UpsertRun`、`GetRunTopology`）；
     - **`SyncPlannedTopology(ctx context.Context, client NibRunStoreClient, runID, displayName string, planned *plan.Plan, state *run.GetRunStateResp) (*nibclient.RunRecord, error)`**：
       - 前置校验：`client == nil` 或 `state == nil` 返回 `ErrNilDependency`，`planned == nil` 返回 `ErrPlanRequired`，`strings.TrimSpace(runID) == ""` 返回 `ErrInvalidCloneRequest`；遇到不支持的 `NodeSpec.Kind`（非静态/延迟静态 `research` 与 `s3_folder`）返回 `ErrUnsupportedNodeKind`；
       - 将 `planned.Nodes()` 按 `node.Address` 升序排列映射为 `[]nibclient.PlannedNode`：每项使用节点自身 `state.Nodes[addr].Gen`（缺省为 `0`）计算 `TaskID = model.TaskID(owner, uint64(gen+1))`，`Executor` 映射 `"r42.research.v1"` / `"r42.s3_folder.v1"`，`TaskKind` 映射 `"research"` / `"s3_folder"`，`DisplayName = node.Address`，`DependsOn` 按直接上游地址升序排列且显式使用**各上游 `u` 自身的 `state.Nodes[u].Gen + 1`** 计算确定性 `TaskID`；
       - 调用 `client.UpsertRun(ctx, nibclient.UpsertRunRequest{RunID: runID, Namespace: brand.DefaultR42().AppName, Service: brand.DefaultR42().AppName, RunKind: "research_dag", DisplayName: displayName, Labels: map[string]string{"r42.status": state.Status}, PlannedNodes: plannedNodes})`。
- **严禁触碰的禁区**：
  - 严禁修改 Stage 1 冻结的 `contracts/actors/*_spec.go`、`internal/actor/gen/*/*.gen.go` 或 `verification/tla/generated/*`；
  - 严禁在本片引入未接入调用链的跨命名空间 `BlobGrantClient`（多租户跨命名空间 `CreateBlobGrant` 留待 Stage 6 按需接入）；
  - 严禁在本片实现 HTTP REST 路由（Stage 5）或 `daprd` 进程宿主装配（分片 `030`）；
  - 严禁原地修改 `req.SourcePlan` 或 `req.SourceSnapshot`，严禁导入 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}`。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `internal/controlplane/runsvc/dispatcher.go` | 新增线程安全 `NextStatusRev()` 与 `InvalidateNodes(addrs)`（`< 30 LOC`） |
| Create | `internal/controlplane/runsvc/lifecycle.go` | `NibLifecycleClient`/`LifecycleController` 与 `Pause`/`Resume`（双键 `DECISION_ANSWERED`）/`RerunNode` 控制 |
| Create | `internal/controlplane/runsvc/diverge_clone.go` | `CloneOrDiverge` 上游闭环校验、Kahn 拓扑序零派发快进结算与 `InitialSnapshot` 深拷贝 |
| Create | `internal/controlplane/runsvc/runstore_sync.go` | `NibRunStoreClient` 与确定性排序 `SyncPlannedTopology` 混合 DAG `UpsertRun` 同步 |
| Create | `internal/controlplane/runsvc/lifecycle_test.go` | 联合真实 `RunActor`（`MemHarness`）+ 真实 `internal/diverge` + 桩 `nib` client 的单测与 5 探针对抗测试 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **核心集成单测（`internal/controlplane/runsvc/lifecycle_test.go`，挂载真实 `*run.RunActor` + `MemHarness` + 真实 `internal/diverge` + 桩 `NibLifecycleClient`/`NibRunStoreClient`）**：
   - `Pause(COOPERATIVE)` 向在途节点发送 `PauseTask(Source=manual)` 且 `RunActor` 进入 `PAUSING`；`Pause(IMMEDIATE)` 发送 `CancelTask` 且 `RunActor` 立即进入 `PAUSED`；与 `Dispatcher` 共享 `NextStatusRev()` 保证 `StartRun(rev=2) → Pause(rev=3) → SettlePause(rev=4)` 严格递增；
   - `Resume` 从 `GetTaskResp.ControlVersion` 推算 `ControlVersion = max(mem, observed) + 1`，对 `DECISION_ANSWERED` 任务透传 `DecisionID` 并上报状态与审计事件；
   - `RerunNode` 在 `PAUSING`/终态被拒绝时零缓存清理、零审计写入；合法状态下递增目标及传递下游 `Gen` 并经 `Dispatcher.InvalidateNodes` 清除旧世代 `RuntimeSnapshot`；
   - `SyncPlannedTopology` 产出的 `UpsertRunRequest` 满足 `Namespace == "r42"`、`Service == "r42"`、`PlannedNodes` 与 `DependsOn` 确定性升序且使用各上游自身 `Gen+1` 对应 `TaskID`。
2. **`TestRunLifecycle_Adversarial`（5 探针）**：
   - Probe 1（双键 `DECISION_ANSWERED` 与 `GetTask` 5xx Fail-Closed）：在途任务为 `DECISION_ANSWERED` 时 `Resume(ctx, runID, nil)` 返回 `ErrDecisionIDRequired`；`GetTask` 返回 `503` 时 Fail-Closed 返回错误，两种情形均不修改 `RunActor` 且零调用 `ResumeTask`；
   - Probe 2（`Diverge` Kahn 拓扑序快进与全图 `Fork` 零误钉）：(a) 源 Run `A -> B -> C`（均已 `SUCCEEDED`）对 `B` 执行 `CloneOrDiverge`（覆写 `qc { max_rounds = 4 }`），断言新 Run 中 `A` 直接 `SUCCEEDED` 且 `ArtifactPinned == true`（零 `nib` 提交）、`B`/`C` 为 `PENDING`，随后 `Dispatcher.StepOnce` 仅派发 `B` 且 `B` 读到 `A` 钉住产物，原 `SourcePlan`/`SourceSnapshot` 零污染；(b) 全图 `Fork`（`OverrideHCL=="" && TargetNodeAddr==""`）断言 `ClonedAddrs` 为空且所有节点保持 `PENDING`；
   - Probe 3（`Diverge` 非法 HCL 与缺失 `SourceSnapshot` 零副作用）：非法 `OverrideHCL` 返回非空 `err` + `Diagnostics`；源节点 `SUCCEEDED` 但 `SourceSnapshot` 缺条目时返回 `ErrInvalidCloneRequest`；两种情形 `targetActor` 均保持 `UNSET`；
   - Probe 4（`RerunNode` 后 `SyncPlannedTopology` 世代更新）：对 `B` 执行 `RerunNode` 后调用 `SyncPlannedTopology`，断言 `B` 与下游 `C` 的 `PlannedNode.TaskID` 推进到 `Gen+1`、`C.DependsOn` 指向 `B` 新 `TaskID`，而 `A` 保持原 `TaskID`；
   - Probe 5（并发控制与 `goleak`）：并发 `Pause`/`SyncPlannedTopology`/`NextStatusRev` 下 `controlVersion` 与 `statusRev` 严格单调无竞争（`-race` 零竞争且 `goleak.VerifyNone(t)` 零泄漏）。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/controlplane/runsvc/...`（CGO 可用时带 `-race`）全绿且 `goleak` 零泄漏。
2. 零 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}` 导入，零修改 Stage 1 冻结产物。
3. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
