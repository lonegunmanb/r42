# 分片 007：`OperatorActor("global")` 全局控制与 Run 索引规约（Go + TLA+ 模型先行）

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle III & V）与 [docs/architecture-contract.md](../architecture-contract.md)（§2.1）。
> **所属阶段**：Stage 1（TLA+ 模型先行：四大控制面 Actor 与四阶段研究状态机 · 第 3 片）
> **前置依赖**：Stage 0（`001`–`004`）
> **工作量预算**：`C=3 (internal/actor/operator/domain 纯状态机与索引投影 / contracts/actors/operator_spec.go 与 internal/actor/gen/operator 双端生成 / 只读 proofs.lock.json 校验与双负控变异), B=2 (nib/actorspec + nib/actorrt.MemHarness 边界 + tools/specgen/tlcrunner 边界), L=0 (纯新增包，零存量业务包改写), S=4 (全局模式 NONE/PAUSED/ESTOP 与单调 GlobalEpoch 围栏 / 锁态下禁止 AdmitRun / 修订号严格单调的 ReportRunStatus 与终态不可变 / ReconcileRunIntent 按 epoch 派发且不触及终态), G=2 (真实 TLC 模型检验 + proofs.lock.json + hookspurity + formallock) => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：以 TLA+ 模型先行方式定义并生成 `r42` 全局调度控制与 Run 目录索引 Actor **`OperatorActor("global")`**，在单 Actor 边界内证明全局 `PAUSED` / `ESTOP` 锁态准入隔离、单调 `GlobalEpoch` 围栏、Run 状态上报修订号单调性与终态不可变性（跨 `Operator × Run` 的联合异步投递与重放证明留给分片 `010`）：
  1. **纯域状态核（`internal/actor/operator/domain/`，100% 通过 `tools/hookspurity` `HP001`–`HP005`）**：
     - **全局控制状态（`control.go`）**：维护 `GlobalMode ∈ {"NONE", "PAUSED", "ESTOP"}`、`GlobalEpoch int`（严格单调递增）、以及每 Run 持久化待下发控制意图 `PendingIntent[runID] ∈ {"NONE", "PAUSE", "ESTOP", "RESUME"}` 与 `IntentEpoch[runID]`；
       - `NONE → PAUSED`（全局协作暂停）、`NONE|PAUSED → ESTOP`（全局急停，优先级最高）、`PAUSED|ESTOP → NONE`（全局恢复）每次合法切换均将 `GlobalEpoch` 递增 `+1`；
       - 任何处于终态（`SUCCEEDED`/`FAILED`）的 Run 永不被写入新 `PendingIntent`；
     - **Run 目录索引与准入守卫（`catalog.go`）**：维护 `RunCatalogEntry{RunID, Status, IndexRev, CreatedAtUnix, UpdatedAtUnix}`（所有时间戳由调用方通过请求注入，严禁 `time.Now()`，满足 `HP004`）；
       - `domain.AdmitRun` 仅在 `GlobalMode == "NONE"` 且 `runID` 未登记时放行，写入初始态 `QUEUED` 与 `IndexRev = 1`；在 `PAUSED`/`ESTOP` 锁态下返回哨兵错误 `ErrGlobalAdmissionLocked`（注意分层错误契约：`OperatorActor.AdmitRun` 因前置 `s.Require(ctrl.GlobalMode == "NONE")` 守卫，在锁态下于 Actor 边界直接返回 `actorrt.ErrGuardRejected`，而直调 `domain.AdmitRun` 返回 `ErrGlobalAdmissionLocked`，单测按层分别断言）；
       - `ReportRunStatus` 强制执行**修订号严格单调守卫**（`req.Rev > current.IndexRev`，防乱序旧上报回退目录态）与**终态不可变守卫**（已达 `SUCCEEDED`/`FAILED` 的 Run 拒绝一切后续状态覆盖），进入终态时同步清空其 `PendingIntent`；
     - **冷启动恢复与投影（`state.go`）**：所有结构体数据模型仅用值接收者或自由函数（`HP005` 合规），严禁包级可变 `var` 或 `regexp.MustCompile`（`HP003`）。
  2. **形式化规约与双端生成（`contracts/actors/operator_spec.go` → `internal/actor/gen/operator` + `verification/tla/generated/Operator.{tla,cfg}`）**：
     - 指令头：`//sofa:actor name=Operator type=OperatorActor package=operator domain_type=OperatorDomain`（标准 Dapr Actor 运行时 `nib/actorrt`，持久化经 `PersistedEnvelope` 单键原子保存）；
     - **精确有限模型与一一对应 `//tla:model_set` / `//tla:bound`**（控制 TLC 状态图 `<= 30k` 态，实测约 `~20k` 态，验证 `< 5s`；**严禁在 `s.Require(...)` 中硬编码任何 TLA+ 上界常量**，防止 `gen_go.go` 将模型上界编译进生产 Go 守卫）：
       - `//tla:model_set Runs = {r1, r2}`（匹配请求字段 `RunID`）
       - `//tla:model_set RunStates = {RUNNING, PAUSED, SUCCEEDED, FAILED}`（匹配请求字段 `RunState`，符合 `nib/specgen` `hint + "s"` 规则；`QUEUED` 由 `AdmitRun` 写入，`PAUSING` 在 `OperatorActor` 中与 `PAUSED` 行为等价故模型内折叠）
       - `//tla:bound MaxGlobalEpoch = 3`（匹配 `Ctrl.GlobalEpoch`，由 `gen_tla.go` 自动 `ClampMaxGlobalEpoch`）
       - `//tla:bound MaxIndexRev = 3`（匹配 `Ctrl.IndexRev`）
       - `//tla:bound MaxIntentEpoch = 3`（匹配 `Ctrl.IntentEpoch`）
       - `//tla:bound MaxRev = 3`（匹配 `ReportRunStatusRequest.Rev`，由 `gen_tla.go` 自动限定 `req_rev \in 0..MaxRev`）
       - `//tla:bound MaxEpoch = 3`（匹配 `AckRunIntentRequest.Epoch`）
       - `OperatorCtrl` 字段（全部动作内对 map 的读写必须使用 `actorspec.MapGet`/`actorspec.MapSet`/`actorspec.MapDelete`，全部递增必须写成 `x = x + 1` 严禁 `x++`；**Go 零值与 TLA+ 初始值对齐约束**：Go `map[string]string` 缺省键返回 `""` 而 TLA+ 初始化为 `"NONE"`，因此已登记判断必须基于 `actorspec.MapGet(ctrl.IndexRev, req.RunID) == 0` / `>= 1`，字符串 map 判空必须写 `v == "" || v == "NONE"` / `v != "" && v != "NONE"`，清除字符串 map 项必须用 `actorspec.MapDelete(&ctrl.PendingIntent, req.RunID, "NONE")`）：
         - `GlobalMode string` (`tla:"kind=Scalar, values={NONE,PAUSED,ESTOP}"`)
         - `GlobalEpoch int` (`tla:"kind=Scalar"`)
         - `RunIndex map[string]string` (`tla:"kind=Map, elem=Runs, values={NONE,QUEUED,RUNNING,PAUSED,SUCCEEDED,FAILED}"`)
         - `IndexRev map[string]int` (`tla:"kind=Map, elem=Runs"`)
         - `PendingIntent map[string]string` (`tla:"kind=Map, elem=Runs, values={NONE,PAUSE,ESTOP,RESUME}"`)
         - `IntentEpoch map[string]int` (`tla:"kind=Map, elem=Runs"`)
         - `TerminalOutcome map[string]string` (`tla:"kind=Map, elem=Runs, values={NONE,SUCCEEDED,FAILED}"`，终态不可变粘性见证)
         - `AdmissionUnderLock bool`（负控检测见证，正常路径永为 `false`）
     - **显式 `//sofa:rpc` 动作清单（无 Go `for` 循环，分支一律使用 `if / else if / else` 严禁 `switch`，`readonly=true` 查询体仅含单条 `dom.*` 委托调用）**：
       1. `OnAdmitRun` (`//sofa:rpc method=AdmitRun req=AdmitRunRequest resp=*AdmitRunAck`，含 `RunID string`)：`s.Require(ctrl.GlobalMode == "NONE")`、`s.Require(actorspec.MapGet(ctrl.IndexRev, req.RunID) == 0)`；紧接守卫之后显式记录见证 `if ctrl.GlobalMode != "NONE" { ctrl.AdmissionUnderLock = true }`（合法路径下恒为 `false`，负控移除锁守卫后立刻翻 `true` 证伪 `Inv_NoAdmissionUnderLock`）；设 `RunIndex[r] = "QUEUED"`、`IndexRev[r] = 1`；
       2. `OnTriggerGlobalPause` (`//sofa:rpc method=TriggerGlobalPause req=GlobalModeRequest resp=*GlobalModeAck`)：`s.Require(ctrl.GlobalMode == "NONE")`；设 `ctrl.GlobalMode = "PAUSED"`、`ctrl.GlobalEpoch = ctrl.GlobalEpoch + 1`；
       3. `OnTriggerGlobalEStop` (`//sofa:rpc method=TriggerGlobalEStop req=GlobalModeRequest resp=*GlobalModeAck`)：`s.Require(ctrl.GlobalMode != "ESTOP")`；设 `ctrl.GlobalMode = "ESTOP"`、`ctrl.GlobalEpoch = ctrl.GlobalEpoch + 1`；
       4. `OnTriggerGlobalResume` (`//sofa:rpc method=TriggerGlobalResume req=GlobalModeRequest resp=*GlobalModeAck`)：`s.Require(ctrl.GlobalMode != "NONE")`；设 `ctrl.GlobalMode = "NONE"`、`ctrl.GlobalEpoch = ctrl.GlobalEpoch + 1`；
       5. `OnReconcileRunIntent` (`//sofa:rpc method=ReconcileRunIntent req=ReconcileRunIntentRequest resp=*ReconcileRunIntentAck`，含 `RunID string`)：`s.Require(actorspec.MapGet(ctrl.IndexRev, req.RunID) >= 1)`、`cur := actorspec.MapGet(ctrl.RunIndex, req.RunID)`、`s.Require(cur != "SUCCEEDED" && cur != "FAILED")`、`s.Require(actorspec.MapGet(ctrl.IntentEpoch, req.RunID) < ctrl.GlobalEpoch)`；设 `IntentEpoch[r] = ctrl.GlobalEpoch`，用 `if / else if / else` 按 `ctrl.GlobalMode` 写入 `PendingIntent[r]`（`PAUSED -> "PAUSE"`、`ESTOP -> "ESTOP"`、`NONE -> "RESUME"`）；
       6. `OnReportRunStatus` (`//sofa:rpc method=ReportRunStatus req=ReportRunStatusRequest resp=*ReportRunStatusAck`，含 `RunID string`, `RunState string`, `Rev int`)：`s.Require(actorspec.MapGet(ctrl.IndexRev, req.RunID) >= 1)`、`cur := actorspec.MapGet(ctrl.RunIndex, req.RunID)`、`s.Require(cur != "SUCCEEDED" && cur != "FAILED")`、`s.Require(req.Rev > actorspec.MapGet(ctrl.IndexRev, req.RunID))`；设 `RunIndex[r] = req.RunState`、`IndexRev[r] = req.Rev`；若 `req.RunState == "SUCCEEDED" || req.RunState == "FAILED"` 则调用 `actorspec.MapDelete(&ctrl.PendingIntent, req.RunID, "NONE")` 且置 `TerminalOutcome[r] = req.RunState`；
       7. `OnAckRunIntent` (`//sofa:rpc method=AckRunIntent req=AckRunIntentRequest resp=*AckRunIntentAck`，含 `RunID string`, `Epoch int`)：`curIntent := actorspec.MapGet(ctrl.PendingIntent, req.RunID)`、`s.Require(curIntent != "" && curIntent != "NONE" && req.Epoch == actorspec.MapGet(ctrl.IntentEpoch, req.RunID))`；调用 `actorspec.MapDelete(&ctrl.PendingIntent, req.RunID, "NONE")`；
       8. `OnListRuns` (`//sofa:rpc method=ListRuns readonly=true req=ListRunsRequest resp=*ListRunsResp`) 与 `OnGetGlobalState` (`//sofa:rpc method=GetGlobalState readonly=true req=GetGlobalStateRequest resp=*GetGlobalStateResp`)：体部仅含单条 `dom.ListRuns(ctrl, req)` / `dom.GetGlobalState(ctrl, req)` 只读查询委托。
     - **5 条单状态安全不变量（严格单语句 `return <expr>`，使用 `actorspec.MapForAll`/`Implies`/`MapGet`，零值与 `"NONE"` 兼容）**：
       - `Inv_NoAdmissionUnderLock`：`return !ctrl.AdmissionUnderLock`；
       - `Inv_IntentEpochBoundedByGlobal`：`return actorspec.MapForAll(ctrl.IntentEpoch, func(r string, ep int) bool { return ep <= ctrl.GlobalEpoch })`；
       - `Inv_TerminalRunNeverTargeted`：`return actorspec.MapForAll(ctrl.RunIndex, func(r string, st string) bool { return actorspec.Implies(st == "SUCCEEDED" || st == "FAILED", actorspec.MapGet(ctrl.PendingIntent, r) == "" || actorspec.MapGet(ctrl.PendingIntent, r) == "NONE") })`；
       - `Inv_TerminalOutcomeImmutable`：`return actorspec.MapForAll(ctrl.TerminalOutcome, func(r string, out string) bool { return actorspec.Implies(out != "" && out != "NONE", actorspec.MapGet(ctrl.RunIndex, r) == out) })`；
       - `Inv_ActiveRunHasPositiveRev`：`return actorspec.MapForAll(ctrl.RunIndex, func(r string, st string) bool { return actorspec.Implies(st != "" && st != "NONE", actorspec.MapGet(ctrl.IndexRev, r) >= 1) })`。
     - 使用 `go run ./tools/specgen/cmd/specgen --spec contracts/actors/operator_spec.go --go-out internal/actor/gen/operator --tla-out verification/tla/generated --verify --update-lock` 生成产物并更新 `verification/tla/generated/proofs.lock.json`。
  3. **Tier-1 `MemHarness` 与 Tier-3 真实 TLC 正负控测试**：
     - `internal/actor/gen/operator/actor_test.go`（`package operator`）：通过 `nib/actorrt.NewMemHarness()` 验证全局锁态拒绝准入（断言 `actorrt.ErrGuardRejected`）、单调修订号拒收旧上报、终态免疫控制意图、经 `harness.StateManager().SimulateDeactivate()` 重建 Actor 验证冷启动持久化恢复，以及 `harness.StateManager().FailNextSave = true` 写失败零脏写；
     - `internal/actor/gen/operator/formal_test.go`（`package operator`，`//go:build formal`）：只读校验 `proofs.lock.json`（过 `tools/formallock`）+ 2 个 `t.TempDir()` 变异负控（变异 1：移除 `OnAdmitRun` 的 `ctrl.GlobalMode == "NONE"` 守卫使 `AdmissionUnderLock` 翻 `true` 触发 `Inv_NoAdmissionUnderLock` 违规；变异 2：移除 `OnReconcileRunIntent` 的终态排除守卫触发 `Inv_TerminalRunNeverTargeted` 违规；均断言 `err == nil && res.ExitCode != 0`）。
- **严禁触碰的禁区**：
  - 严禁在本片实现 `OperatorActor → RunActor` 的跨 Actor RPC 调用客户端或 HTTP REST 接口（跨 Actor 联合模型在分片 `010`，控制面装配在 Stage 4）；
  - 严禁手改 `internal/actor/gen/operator/*.gen.go` 或 `verification/tla/generated/*`；
  - 严禁触碰存量 v1 代码。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/actor/operator/domain/state.go` | 根域状态结构、全局模式常量与哨兵错误定义（`ErrGlobalAdmissionLocked` 等） |
| Create | `internal/actor/operator/domain/control.go` | 全局 `PAUSED`/`ESTOP`/`NONE` 切换、`GlobalEpoch` 单调推进与 `ReconcileRunIntent`/`AckRunIntent` 归约 |
| Create | `internal/actor/operator/domain/catalog.go` | `AdmitRun` 准入守卫、`ReportRunStatus` 单调修订号与终态不可变更新、只读目录投影 |
| Create | `internal/actor/operator/domain/state_test.go` | 覆盖锁态准入（`ErrGlobalAdmissionLocked`）、单调修订号、终态不可变、`TestOperatorDomain_Adversarial` 五探针测试 |
| Create | `contracts/actors/operator_spec.go` | `OperatorActor` Dapr Actor 规约、9 个 `//sofa:rpc` 动作、`//tla:model_set`/`//tla:bound` 与 5 条 `Inv_*` |
| Create | `internal/actor/gen/operator/domain_iface.gen.go`、`internal/actor/gen/operator/operator_actor.gen.go` | `tools/specgen` 生成的 Dapr Actor 代码（`package operator`，零手改） |
| Create | `internal/actor/gen/operator/logic.go` | `package operator` 极薄纯适配层，委托 `internal/actor/operator/domain`（受 `hookspurity` 守护） |
| Create | `internal/actor/gen/operator/actor_test.go` | `package operator` 基于 `nib/actorrt.NewMemHarness()`、`StateManager().SimulateDeactivate()` 与 `FailNextSave` 的集成测试 |
| Create | `internal/actor/gen/operator/formal_test.go` | `package operator` `//go:build formal` 只读 `proofs.lock.json` 校验 + 2 个变异负控测试 |
| Create/Update | `verification/tla/generated/Operator.tla`、`Operator.cfg`、`proofs.lock.json` | `tools/specgen --tla-out --verify --update-lock` 生成产物（零手改） |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **Tier-1 领域与 `MemHarness` 测试**：覆盖 `AdmitRun` 正常准入/重复拒绝/`PAUSED` 与 `ESTOP` 锁态拒绝（domain 层断言 `ErrGlobalAdmissionLocked`、Actor 层断言 `actorrt.ErrGuardRejected`）、`NONE -> PAUSED -> ESTOP -> NONE` `GlobalEpoch` 严格递增（且生产中超过 `3` 次切换仍正常递增不被 TLA+ 上界卡死）、`ReconcileRunIntent` 按 epoch 幂等派发且跳过终态、`AckRunIntent` 校验旧 epoch 拒绝与匹配 epoch 清零、`ReportRunStatus` 拒绝旧/相等 `Rev`、拒绝覆盖终态。
2. **`TestOperatorDomain_Adversarial`（5 探针）**：
   - Probe 1：`r1` 达终态 `SUCCEEDED`、`r2` 仍 `RUNNING` 时触发全局 `ESTOP`，验证仅 `r2` 收到 `PendingIntent="ESTOP"`、`r1` 保持 `NONE`；
   - Probe 2：向 `r1` 乱序上报 `Rev=3 (PAUSED)` 后再延迟上报 `Rev=2 (RUNNING)`，验证 `RunIndex[r1]` 与 `IndexRev[r1]` 绝不回退；
   - Probe 3：通过 `harness.StateManager().SimulateDeactivate()` 重建 `OperatorActor`，断言 `GlobalMode`、`GlobalEpoch`、`PendingIntent` 与 Run 目录完整保留；
   - Probe 4：设置 `harness.StateManager().FailNextSave = true` 注入保存失败，验证 `GlobalMode` 与 `RunIndex` 不暴露未提交状态；
   - Probe 5：旧 `AckRunIntent(Epoch=1)` 在 `GlobalEpoch=2` 下到达时不得清除新 `PendingIntent`（epoch 围栏验证）。
3. **Tier-3 形式化测试**：`go test -tags=formal -count=1 ./internal/actor/gen/operator/...` 验证 `<= 30k` 态、0s 只读锁命中与 2 个负控变异均触发 TLC `err == nil && res.ExitCode != 0`。

---

## 4. 验收门禁

1. `go run ./tools/hookspurity/cmd/hookspurity ./internal/actor/operator/... ./internal/actor/gen/operator/...` 零告警。
2. `go test -tags=formal -count=1 ./internal/actor/gen/operator/...` 正负控全绿。
3. `go run ./scripts/check-go-quality.go --full --all-tla` 全 5 阶段绿灯退出码 `0`。
