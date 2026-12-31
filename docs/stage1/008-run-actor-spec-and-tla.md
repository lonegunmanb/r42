# 分片 008：`RunActor("<run_id>")` DAG 调度、局部故障隔离与生命周期规约（Go + TLA+ 模型先行）

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle III & V）与 [docs/architecture-contract.md](../architecture-contract.md)（§2.1、§5.3）。
> **所属阶段**：Stage 1（TLA+ 模型先行：四大控制面 Actor 与四阶段研究状态机 · 第 4 片）
> **前置依赖**：Stage 0（`001`–`004`）
> **工作量预算**：`C=3 (internal/actor/run/domain 纯 DAG/for_each/局部隔离/Diverge 状态核 / contracts/actors/run_spec.go 与 internal/actor/gen/run 双端生成 / 只读 proofs.lock.json 校验与双负控变异), B=2 (nib/actorspec + nib/actorrt.MemHarness 边界 + tools/specgen/tlcrunner 边界), L=0 (纯新增包，零存量业务包改写), S=4 ((Gen,Attempt) 过期回调围栏与 Rerun 级联失效 / 默认局部故障隔离 vs fail_fast / 3 步 AckTaskTerminal 终态确认前不得结束 Run / 协作与立即 Pause 及排队 Resume), G=2 (真实 TLC 模型检验 + proofs.lock.json + hookspurity + formallock) => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：以 TLA+ 模型先行方式定义并生成 `r42` 单次执行控制面 Actor **`RunActor("<run_id>")`**，在单 Actor 边界内证明 DAG 节点派发、`(Gen, Attempt)` 过期回调围栏、默认局部故障隔离与可选 `fail_fast`、3 步 `AckTaskTerminal` 确认前置条件、协作/立即暂停与排队恢复、单节点 `Rerun` 级联失效以及终态不可变性（跨 `Operator × Run` 与 `Run × nib TaskActor` 联合证明留给分片 `010`）：
  1. **纯域状态核（`internal/actor/run/domain/`，100% 通过 `tools/hookspurity` `HP001`–`HP005`）**：
     - **根状态与快照结构（`state.go`）**：定义 `RunState`、`NodeRecord{Addr, Status, Gen, Attempt, AckPending, ArtifactPinned, ResultUnknown, UpstreamAddrs}`、`DivergeClonePlan` 及哨兵错误（`ErrRunNotInitialized`、`ErrStaleCallback`、`ErrAckPending`、`ErrDAGIncomplete` 等）；所有时间戳与随机 ID 均由调用方注入（`HP004`），仅用值接收者或自由函数（`HP005`），严禁 `regexp.MustCompile` 或包级可变 `var`（`HP003`）；
     - **DAG 就绪与局部故障隔离（`dag.go`）**：
       - **默认局部故障隔离（`FailFast == false`）**：某个节点进入 `FAILED` 后，仅阻断其直接及传递下游节点（标记为 `BLOCKED`），所有无依赖关系的兄弟分支继续正常就绪与派发；当所有已规划/物化节点均为终态或 `BLOCKED` 时 `domain.FinishRun` 放行并判定终态；
       - **可选 `FailFast == true`**：任一节点进入 `FAILED` 立刻置 `FailFastTriggered = true`，停止派发任何新的 `PENDING` 节点，待在途节点排空并完成 `AckNodeTerminal` 后进入终态 `FAILED`；
     - **一次性 `for_each` 物化与 7 天 `RESULT_UNKNOWN` 边界（`foreach.go`）**：
       - 每个 `for_each` 模板节点仅允许物化一次（由 `MaterializedForEach[addr] = true` 幂等护栏保证），物化后将实例节点写入 DAG 并不可重复展开；
       - 纯域函数 `MarkResultUnknown(addr, elapsedHours)` 在超出 `168h`（7 天）未收到终态回执时将目标节点标定为 `RESULT_UNKNOWN` 并解除死锁；
     - **生命周期控制与 `Rerun` 级联失效（`control.go`）**：
       - `Pause(COOPERATIVE)` 在存在在途 `DISPATCHED` 节点时进入 `PAUSING`，待全部在途节点回执排空后由 `SettlePause` 转入 `PAUSED`；若在 `PAUSING` 期间收到 `Resume`，记录 `QueuedResume = true` 并在排空后自动切回 `RUNNING`；`Pause(IMMEDIATE)` 立即转入 `PAUSED`；
       - `RerunNode(addr)` 仅在 `!FailFastTriggered` 且目标节点已终态且 `!AckPending` 时放行，将目标节点及其全部传递下游的 `Gen` 递增 `+1`、`Attempt` 归零、状态重置为 `PENDING`、`ArtifactPinned = false`；
     - **`Diverge` 克隆规划（`diverge.go`）**：`PlanDivergeClone(overrideTargets)` 纯计算新 Run 的非重跑上游只读产物引用表与待重跑子图集合（零 I/O）。
  2. **形式化规约与双端生成（`contracts/actors/run_spec.go` → `internal/actor/gen/run` + `verification/tla/generated/Run.{tla,cfg}`）**：
     - 指令头：`//sofa:actor name=Run type=RunActor package=run domain_type=RunDomain`（标准 Dapr Actor 运行时 `nib/actorrt`，持久化经 `PersistedEnvelope` 单键原子保存）；
     - **精确有限模型与一一对应 `//tla:model_set` / `//tla:bound`**（控制 TLC 状态图 `<= 30k` 态，验证 `< 5s`；**严禁在 `s.Require(...)` 中硬编码任何 TLA+ 上界常量**；全部递增必须写成 `x = x + 1` 严禁 `x++`；分支一律使用 `if / else if / else` 严禁 `switch`；**动作体内严禁使用闭包/`actorspec.MapForAll`（`[SPEC001]` 禁止），改用 `actorspec.MapTrueCount` 聚合布尔 map；map 写入必须使用 `actorspec.MapSet(&ctrl.<Field>, req.NodeID, ...)` 严禁直接下标赋值**）：
       - `//tla:model_set Nodes = {n1, n2}`（匹配请求字段 `NodeID`）
       - `//tla:model_set Outcomes = {SUCCEEDED, FAILED}`（匹配请求字段 `Outcome`）
       - `//tla:model_set PauseModes = {COOPERATIVE, IMMEDIATE}`（匹配请求字段 `PauseMode`）
       - `//tla:bound MaxGen = 1`（匹配 `Ctrl.Gen` 与 `TaskTerminalRequest.Gen`，覆盖 `0 -> 1` `Rerun` 围栏）
       - `//tla:bound MaxAttempt = 2`（匹配 `Ctrl.Attempt` 与 `TaskTerminalRequest.Attempt`）
       - `RunCtrl` 字段（**Go 零值与 TLA+ 初始值对齐约束**：`NodeState` 缺省键在 Go 返回 `""`、在 TLA+ 为 `"PENDING"`，因此未派发判断一律写成 `st == "" || st == "PENDING"`；`TerminalOutcome` 判空一律写成 `out == "" || out == "NONE"`）：
         - `RunStatus string` (`tla:"kind=Scalar, values={UNSET,RUNNING,PAUSING,PAUSED,SUCCEEDED,FAILED}"`)
         - `FailFast bool`（在 `InitRun` 一次性冻结）
         - `FailFastTriggered bool`
         - `QueuedResume bool`
         - `TerminalOutcome string` (`tla:"kind=Scalar, values={NONE,SUCCEEDED,FAILED}"`，终态粘性见证)
         - `NodeState map[string]string` (`tla:"kind=Map, elem=Nodes, values={PENDING,DISPATCHED,SUCCEEDED,FAILED}"`)
         - `InFlight map[string]bool` (`tla:"kind=Map, elem=Nodes"`，用于动作内 `actorspec.MapTrueCount(ctrl.InFlight) == 0` 排空检查)
         - `Failed map[string]bool` (`tla:"kind=Map, elem=Nodes"`，用于动作内 `actorspec.MapTrueCount(ctrl.Failed) > 0` 终态判定)
         - `Gen map[string]int` (`tla:"kind=Map, elem=Nodes"`)
         - `Attempt map[string]int` (`tla:"kind=Map, elem=Nodes"`)
         - `AckPending map[string]bool` (`tla:"kind=Map, elem=Nodes"`)
         - `StaleCallbackAccepted bool`（负控检测见证，正常路径恒为 `false`）
         - `IllegalDispatch bool`（负控检测见证，正常路径恒为 `false`）
     - **显式 `//sofa:rpc` 动作清单（每个写动作均调用对应 `dom.<Method>(...)` 以确保 `RunDomainLogic` 合成并原子持久化 `env.Domain`）**：
       1. `OnInitRun` (`//sofa:rpc method=InitRun req=InitRunRequest resp=*InitRunAck`，含 `FailFast bool`)：`s.Require(ctrl.RunStatus == "UNSET")`；设 `ctrl.RunStatus = "RUNNING"`、`ctrl.FailFast = req.FailFast`；调用 `dom.InitRun(ctrl, req)`；
       2. `OnDispatchNode` (`//sofa:rpc method=DispatchNode req=NodeActionRequest resp=*NodeActionAck`，含 `NodeID string`)：`s.Require(ctrl.RunStatus == "RUNNING" && !ctrl.FailFastTriggered)`、`cur := actorspec.MapGet(ctrl.NodeState, req.NodeID)`、`s.Require(cur == "" || cur == "PENDING")`；紧接守卫之后显式记录见证 `if ctrl.RunStatus != "RUNNING" || ctrl.FailFastTriggered { ctrl.IllegalDispatch = true }`；通过 `actorspec.MapSet` 更新 `NodeState`=`"DISPATCHED"`、`InFlight`=`true`、`Attempt`=`Attempt+1`、`AckPending`=`false`；调用 `dom.DispatchNode(ctrl, req)`；
       3. `OnTaskTerminal` (`//sofa:rpc method=TaskTerminal req=TaskTerminalRequest resp=*TaskTerminalAck`，含 `NodeID string`, `Gen int`, `Attempt int`, `Outcome string`)：`s.Require(actorspec.MapGet(ctrl.NodeState, req.NodeID) == "DISPATCHED")`、`s.Require(req.Gen == actorspec.MapGet(ctrl.Gen, req.NodeID) && req.Attempt == actorspec.MapGet(ctrl.Attempt, req.NodeID))`；紧接守卫之后显式记录见证 `if req.Gen != actorspec.MapGet(ctrl.Gen, req.NodeID) || req.Attempt != actorspec.MapGet(ctrl.Attempt, req.NodeID) { ctrl.StaleCallbackAccepted = true }`；通过 `actorspec.MapSet` 更新 `NodeState`=`req.Outcome`、`InFlight`=`false`、`AckPending`=`true`、`Failed`=`(req.Outcome == "FAILED")`；若 `req.Outcome == "FAILED" && ctrl.FailFast` 则置 `ctrl.FailFastTriggered = true`；调用 `dom.TaskTerminal(ctrl, req)`；
       4. `OnAckNodeTerminal` (`//sofa:rpc method=AckNodeTerminal req=NodeActionRequest resp=*NodeActionAck`，含 `NodeID string`)：`s.Require(actorspec.MapGet(ctrl.AckPending, req.NodeID))`；通过 `actorspec.MapSet` 置 `AckPending`=`false`；调用 `dom.AckNodeTerminal(ctrl, req)`；
       5. `OnPauseRun` (`//sofa:rpc method=PauseRun req=PauseRunRequest resp=*PauseRunAck`，含 `PauseMode string`)：`s.Require(ctrl.RunStatus == "RUNNING")`；用 `if req.PauseMode == "IMMEDIATE"` 直接置 `ctrl.RunStatus = "PAUSED"`，否则置 `ctrl.RunStatus = "PAUSING"`；调用 `dom.PauseRun(ctrl, req)`；
       6. `OnSettlePause` (`//sofa:rpc method=SettlePause req=SettlePauseRequest resp=*SettlePauseAck`)：`s.Require(ctrl.RunStatus == "PAUSING")` 且 `s.Require(actorspec.MapTrueCount(ctrl.InFlight) == 0)`；若 `ctrl.QueuedResume` 则设 `ctrl.RunStatus = "RUNNING"` 且 `ctrl.QueuedResume = false`，否则设 `ctrl.RunStatus = "PAUSED"`；调用 `dom.SettlePause(ctrl, req)`；
       7. `OnResumeRun` (`//sofa:rpc method=ResumeRun req=ResumeRunRequest resp=*ResumeRunAck`)：`s.Require(ctrl.RunStatus == "PAUSED" || ctrl.RunStatus == "PAUSING")`；若 `ctrl.RunStatus == "PAUSED"` 则设 `ctrl.RunStatus = "RUNNING"`，否则设 `ctrl.QueuedResume = true`；调用 `dom.ResumeRun(ctrl, req)`；
       8. `OnRerunNode` (`//sofa:rpc method=RerunNode req=NodeActionRequest resp=*NodeActionAck`，含 `NodeID string`)：`s.Require((ctrl.RunStatus == "RUNNING" || ctrl.RunStatus == "PAUSED") && !ctrl.FailFastTriggered)`、`cur := actorspec.MapGet(ctrl.NodeState, req.NodeID)`、`s.Require((cur == "SUCCEEDED" || cur == "FAILED") && !actorspec.MapGet(ctrl.AckPending, req.NodeID))`；通过 `actorspec.MapSet` 更新 `Gen`=`Gen+1`、`Attempt`=`0`、`NodeState`=`"PENDING"`、`Failed`=`false`；调用 `dom.RerunNode(ctrl, req)`；
       9. `OnFinishRun` (`//sofa:rpc method=FinishRun req=FinishRunRequest resp=*FinishRunAck`)：协议层守卫 `s.Require(ctrl.RunStatus == "RUNNING" && actorspec.MapTrueCount(ctrl.InFlight) == 0 && actorspec.MapTrueCount(ctrl.AckPending) == 0)`（规避 Go 稀疏 map 与 TLA+ 全集 map 语义差），并将 DAG 全量完备性校验委托 `dom.FinishRun(ctrl, req)`（若存在未终态且非 `BLOCKED` 节点且 `!FailFastTriggered` 则返回 `ErrDAGIncomplete`）；协议态中若 `ctrl.FailFastTriggered || actorspec.MapTrueCount(ctrl.Failed) > 0` 则设 `ctrl.RunStatus = "FAILED"` 且 `ctrl.TerminalOutcome = "FAILED"`，否则设 `ctrl.RunStatus = "SUCCEEDED"` 且 `ctrl.TerminalOutcome = "SUCCEEDED"`；
       10. `OnGetRunState` (`//sofa:rpc method=GetRunState readonly=true req=GetRunStateRequest resp=*GetRunStateResp`)：体部为单条 `return dom.GetRunState(ctrl, req)`（`specgen` 自动合成只读方法 `QueryGetRunState`）。
     - **5 条单状态安全不变量（仅在 `Inv_*` 中使用 `actorspec.MapForAll`，严格单语句 `return <expr>`）**：
       - `Inv_TerminalRunImmutable`：`return actorspec.Implies(ctrl.TerminalOutcome != "" && ctrl.TerminalOutcome != "NONE", ctrl.RunStatus == ctrl.TerminalOutcome)`；
       - `Inv_TerminalRunNoPendingAck`：`return actorspec.Implies(ctrl.RunStatus == "SUCCEEDED" || ctrl.RunStatus == "FAILED", actorspec.MapForAll(ctrl.AckPending, func(n string, p bool) bool { return !p }))`；
       - `Inv_AckPendingOnlyOnTerminalNode`：`return actorspec.MapForAll(ctrl.AckPending, func(n string, p bool) bool { return actorspec.Implies(p, actorspec.MapGet(ctrl.NodeState, n) == "SUCCEEDED" || actorspec.MapGet(ctrl.NodeState, n) == "FAILED") })`；
       - `Inv_NoStaleCallbackAccepted`：`return !ctrl.StaleCallbackAccepted`；
       - `Inv_NoIllegalDispatch`：`return !ctrl.IllegalDispatch`。
     - 使用 `go run ./tools/specgen/cmd/specgen --spec contracts/actors/run_spec.go --go-out internal/actor/gen/run --tla-out verification/tla/generated --verify --update-lock` 生成产物并更新 `verification/tla/generated/proofs.lock.json`。
  3. **Tier-1 `MemHarness` 与 Tier-3 真实 TLC 正负控测试**：
     - `internal/actor/gen/run/logic.go` 使用无字段零态值接收者结构 `type runLogic struct{}` 满足 `HP005`；
     - `internal/actor/gen/run/actor_test.go`（`package run`）：通过 `nib/actorrt.NewMemHarness()` 验证局部故障隔离 vs `fail_fast`、`(Gen, Attempt)` 过期回调拒收（Actor 边界断言 `actorrt.ErrGuardRejected`，domain 边界断言 `ErrStaleCallback`）、未 `AckNodeTerminal` 时 `FinishRun` 拒绝、协作暂停与排队 `Resume`、通过 `reloadedSM := harness.StateManager().SimulateDeactivate()` 将返回的 `*MemStateManager` 挂载到新实例化的 `RunActor` 验证持久化重载，以及 `harness.StateManager().FailNextSave = true` 写失败零脏写；
     - `internal/actor/gen/run/formal_test.go`（`package run`，`//go:build formal`）：只读校验 `proofs.lock.json`（过 `tools/formallock`）+ 2 个 `t.TempDir()` 变异负控（变异 1：移除 `OnTaskTerminal` 的 `(Gen, Attempt)` 围栏触发 `Inv_NoStaleCallbackAccepted` 违规；变异 2：移除 `OnDispatchNode` 的 `!ctrl.FailFastTriggered` 守卫触发 `Inv_NoIllegalDispatch` 违规；均断言 `err == nil && res.ExitCode != 0`）。
- **严禁触碰的禁区**：
  - 严禁在本片实现真实 `nib` `TaskActor` gRPC/Dapr 派发客户端、`applyeval` HCL 求值或 HTTP/SSE 路由（分属分片 `010`、Stage 2 `015` 与 Stage 4）；
  - 严禁手改 `internal/actor/gen/run/*.gen.go` 或 `verification/tla/generated/*`；
  - 严禁触碰存量 v1 `internal/workflow` 或 `internal/coordinator`。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/actor/run/domain/state.go` | 根域状态结构、`NodeRecord`、`DivergeClonePlan` 与哨兵错误定义 |
| Create | `internal/actor/run/domain/dag.go` | DAG 就绪计算与默认局部故障隔离 / `fail_fast` 归约 |
| Create | `internal/actor/run/domain/foreach.go` | 一次性 `for_each` 物化护栏与 7 天 `RESULT_UNKNOWN` 边界判定 |
| Create | `internal/actor/run/domain/control.go` | 协作/立即 `Pause` 与排队 `Resume`、`RerunNode` 级联失效 |
| Create | `internal/actor/run/domain/diverge.go` | `PlanDivergeClone` 非重跑上游产物引用与重跑子图纯计算 |
| Create | `internal/actor/run/domain/state_test.go` | 覆盖 DAG 局部隔离、`for_each` 一次性物化、`Rerun` 级联失效、`TestRunDomain_Adversarial` 五探针测试 |
| Create | `contracts/actors/run_spec.go` | `RunActor` Dapr Actor 规约、10 个 `//sofa:rpc` 动作、`//tla:model_set`/`//tla:bound` 与 5 条 `Inv_*` |
| Create | `internal/actor/gen/run/domain_iface.gen.go` | `tools/specgen` 生成的 `RunDomainLogic` 接口定义（`package run`，零手改） |
| Create | `internal/actor/gen/run/run_actor.gen.go` | `tools/specgen` 生成的 `RunActor` Dapr Actor 实现（`package run`，零手改） |
| Create | `internal/actor/gen/run/logic.go` | `package run` 无字段值接收者纯适配层 `runLogic`，委托 `internal/actor/run/domain`（受 `hookspurity` 守护） |
| Create | `internal/actor/gen/run/actor_test.go` | `package run` 基于 `nib/actorrt.NewMemHarness()`、`StateManager().SimulateDeactivate()` 与 `FailNextSave` 的集成测试 |
| Create | `internal/actor/gen/run/formal_test.go` | `package run` `//go:build formal` 只读 `proofs.lock.json` 校验 + 2 个变异负控测试 |
| Create | `verification/tla/generated/Run.tla` | `tools/specgen --tla-out` 生成的 TLA+ 规约（零手改） |
| Create | `verification/tla/generated/Run.cfg` | `tools/specgen --tla-out` 生成的 TLC 配置（零手改） |
| Update | `verification/tla/generated/proofs.lock.json` | `tools/specgen --verify --update-lock` 更新的形式化校验锁 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **Tier-1 领域与 `MemHarness` 测试**：覆盖默认局部故障隔离（`n1` 失败仅阻断 `n1` 下游，兄弟 `n2` 照常派发完成）vs `fail_fast`（`n1` 失败后拒绝派发 `n2` 且禁止 `RerunNode`）、`(Gen, Attempt)` 围栏在 `RerunNode` 递增 `Gen` 后拒收旧回执（且生产环境允许 `Gen > 1` 与 `Attempt > 2` 不被 TLA+ 上界卡死）、未完成 `AckNodeTerminal` 或存在未终态节点时拒绝 `FinishRun`、一次性 `for_each` 重复物化幂等拒重、7 天 `RESULT_UNKNOWN` 边界。
2. **`TestRunDomain_Adversarial`（5 探针）**：
   - Probe 1：`n1 -> n3` 串联且与 `n2` 并行，默认模式下 `n1` 失败验证 `n3` 变 `BLOCKED` 而 `n2` 独立成功；
   - Probe 2：`PAUSING` 期间收到 `ResumeRun` 记录 `QueuedResume`，待在途 `n1` 回执后 `SettlePause` 自动回到 `RUNNING` 而非卡死在 `PAUSED`；
   - Probe 3：通过 `reloadedSM := harness.StateManager().SimulateDeactivate()` 挂载新 `*MemStateManager` 并重建 `RunActor`，断言 `Gen`/`Attempt`/`AckPending`/`QueuedResume` 与 `env.Domain` DAG 状态完整保留；
   - Probe 4：设置 `harness.StateManager().FailNextSave = true` 注入保存失败，验证状态机不暴露未提交的 `DISPATCHED` 或终态；
   - Probe 5：`RerunNode(n1)` 后重放旧 `(Gen=0, Attempt=1)` 回调与未来 `(Gen=99, Attempt=1)` 回调均被严格拒绝。
3. **Tier-3 形式化测试**：`go test -tags=formal -count=1 ./internal/actor/gen/run/...` 验证 `<= 30k` 态、0s 只读锁命中与 2 个负控变异均触发 TLC `err == nil && res.ExitCode != 0`。

---

## 4. 验收门禁

1. `go run ./tools/hookspurity/cmd/hookspurity ./internal/actor/run/... ./internal/actor/gen/run/...` 零告警。
2. `go test -tags=formal -count=1 ./internal/actor/gen/run/...` 正负控全绿。
3. `go run ./scripts/check-go-quality.go --full --all-tla` 全 5 阶段绿灯退出码 `0`。
