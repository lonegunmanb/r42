# 分片 005：四阶段研究状态机 `ResearchPhaseGate`（`nib/turnrt` + TLA+ 模型先行）

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle III & IV）与 [docs/architecture-contract.md](../architecture-contract.md)（§3.1）。
> **所属阶段**：Stage 1（TLA+ 模型先行：四大控制面 Actor 与四阶段研究状态机 · 第 1 片）
> **前置依赖**：Stage 0（`001`–`004`）
> **工作量预算**：`C=3 (internal/phasegate/domain 纯状态归约 / contracts/actors/research_phase_gate_spec.go runtime=memory 规约与 Go+TLA+ 生成 / proofs.lock.json 首次落盘与安全/活性双负控), B=2 (nib/actorspec + nib/turnrt 边界 + tools/specgen/tlcrunner 边界), L=0 (纯新增包，零存量 internal/workflow 修改), S=4 (batch=10 checkpoint_pending 锁死 / revise_triage 全降级转 pass vs 打回 Research / r42_request_decision 与协作 Pause 正交挂起恢复 / Cancel 与轮次预算耗尽保护), G=2 (真实 TLC 模型检验 + proofs.lock.json + hookspurity + formallock) => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：用 `nib/specgen` 的 `runtime=memory`（`nib/turnrt`）+ TLA+ 模型先行方法，建立 `r42` v2.0.0 单个研究单元的权威四阶段状态机 **`ResearchPhaseGate`**，以数学穷举验证消除 `Collection`、`Collection QC`、`Closed Research`、`Final QC`、`revise_triage`、`r42_request_decision`、`Cancel` 与协作式 `Pause` 之间的竞态与状态泄漏：
  1. **纯域状态核（`internal/phasegate/domain/`，100% 通过 `tools/hookspurity` `HP001`–`HP005`）**：
     - 可配置运行参数（`MaxCollectionRounds >= 1`、`MaxFinalQCRounds >= 1`、`BatchSize >= 1` 默认 `10`、`PhaseMode ∈ {FULL, COLLECTION_ONLY, RESEARCH_ONLY}`、`FinalQCEnabled`、`ReviseTriageEnabled`）均存于 `Domain` 配置并在 `Start` 时校验（`<= 0` 直接拒绝），由 `Domain` 归约方法返回强类型 `actorspec.Eval[Outcome]`，**严禁把运行期上限字段放进 `Ctrl` 导致状态空间 `27×` 膨胀**；
     - **精确迁移规则**：
       - **入口 `Start`**：`FULL` / `COLLECTION_ONLY` 进入 `COLLECTION`；`RESEARCH_ONLY` 直入 `RESEARCH`；
       - **`COLLECTION` 批次门禁**：每注册 1 条证据递增 `UnreviewedCount`，达到 `BatchSize` 自动置 `CheckpointPending = true` 锁死新采集直至 `AcceptCollectionCheckpoint`（重置 `UnreviewedCount = 0`、`CheckpointPending = false`）；
       - **轮次计数时机**：`CollectionRounds` 在 `COLLECTION_QC` 提交裁决时递增（`Max = 2` 表示最多允许 2 轮 Collection QC，即 1 次返工）；`FinalQCRounds` 在 `FINAL_QC` 提交裁决时递增（`Max = 2` 允许 2 轮 Final QC）；
       - **`COLLECTION_QC` 裁决**：
         - `sufficient`：`COLLECTION_ONLY` → `COMPLETE`；`FULL` → `RESEARCH`；
         - `needs_more` 且 `CollectionRounds < MaxCollectionRounds` → 回到 `COLLECTION`；
         - `needs_more` 且 `CollectionRounds == MaxCollectionRounds`（预算耗尽）：`FULL` 强制转入 `RESEARCH`（携带未闭环缺口继续闭卷研究）；`COLLECTION_ONLY` 降级完结转 `COMPLETE`（保留未满足缺口元数据，绝不非法进入 `RESEARCH`）；
       - **`RESEARCH` 完成**：`FinalQCEnabled == false` → `COMPLETE`；`FinalQCEnabled == true` → `FINAL_QC`；
       - **`FINAL_QC` 裁决与 `revise_triage`**：
         - `pass` → `COMPLETE`；
         - `revise` 且 `ReviseTriageEnabled == true` → `REVISE_TRIAGE`：收到 `ALL_DOWNGRADED` → `COMPLETE`；收到 `HAS_BLOCKER` 或 `TRIAGE_FAIL_OPEN` 时，若 `FinalQCRounds < MaxFinalQCRounds` → `RESEARCH`，否则 → `FAILED(FINAL_QC_BUDGET_EXHAUSTED)`；
         - `revise` 且 `ReviseTriageEnabled == false`：跳过 `REVISE_TRIAGE`，直接按 `FinalQCRounds < MaxFinalQCRounds` 分支至 `RESEARCH` 或 `FAILED(FINAL_QC_BUDGET_EXHAUSTED)`；
       - **正交挂起与恢复（`WAITING_DECISION` 与 `PAUSED` 严格分离）**：
         - `RequestDecision`（仅允许于 `COLLECTION` / `RESEARCH`）：置 `SuspendedFromPhase = Phase` 并转 `WAITING_DECISION`（**保留既有 `PausePending` 不被清零**）；`ResumeFromDecision` 校验 `DecisionEpoch` 后递增 `DecisionEpoch`、恢复 `Phase = SuspendedFromPhase` 并清零 `SuspendedFromPhase = "NONE"`；
         - `RequestPause`（允许于非终态活跃阶段，若已在 `PAUSED` 幂等返回）：置 `PausePending = true`；当到达阶段交接点且下一个目标阶段为非终态（如 `COLLECTION_QC`、`COLLECTION`、`RESEARCH`、`FINAL_QC`）时，排空 `PausePending = false`、记录 `PausedNextPhase = nextPhase` 并转入 `PAUSED`；**终态优先原则**：若交接结果为 `COMPLETE` 或 `FAILED`，直接落入终态并清零 `PausePending = false`（绝不把已完成单元卡在 `PAUSED`）；`ResumeFromPause` 恢复 `Phase = PausedNextPhase` 并清零 `PausedNextPhase = "NONE"`；
       - **`Cancel` 抢占**：任何非终态阶段（含满额配额边界、`WAITING_DECISION`、`PAUSED`）均允许 `Cancel` 直落 `FAILED(CANCELLED)` 并清理所有瞬态字段；终态 `COMPLETE`/`FAILED` 拒绝一切后续迁移。
  2. **形式化规约与单状态不变量（`contracts/actors/research_phase_gate_spec.go` → `internal/phasegate/gen/` + `verification/tla/generated/ResearchPhaseGate.{tla,cfg}`）**：
     - 指令头：`//sofa:actor name=ResearchPhaseGate type=ResearchPhaseGateActor package=phasegate domain_type=ResearchPhaseGateDomain runtime=memory`；
     - **精确 `ResearchPhaseGateCtrl` 字段与一一对应 `//tla:bound Max<Field>`**（杜绝 `nib/specgen` 绑定名不匹配）：
       - `Phase string` (`values={IDLE,COLLECTION,COLLECTION_QC,RESEARCH,FINAL_QC,REVISE_TRIAGE,WAITING_DECISION,PAUSED,COMPLETE,FAILED}`)
       - `PhaseMode string` (`values={FULL,COLLECTION_ONLY,RESEARCH_ONLY}`)
       - `TerminalPhase string` (`values={NONE,COMPLETE,FAILED}`，粘性终态见证字段)
       - `FinalQCEnabled bool`、`ReviseTriageEnabled bool`、`CheckpointPending bool`、`PausePending bool`
       - `SuspendedFromPhase string` (`values={NONE,COLLECTION,RESEARCH}`)
       - `PausedNextPhase string` (`values={NONE,COLLECTION,COLLECTION_QC,RESEARCH,FINAL_QC}`)
       - `CollectionRounds int` ↔ `//tla:bound MaxCollectionRounds = 2`
       - `FinalQCRounds int` ↔ `//tla:bound MaxFinalQCRounds = 2`
       - `UnreviewedCount int` ↔ `//tla:bound MaxUnreviewedCount = 2`
       - `DecisionEpoch int` ↔ `//tla:bound MaxDecisionEpoch = 2`
     - **状态空间卫生铁律（保证 TLC `<= 100k` 态 / `< 15s`）**：离开 `COLLECTION` 必重置 `UnreviewedCount = 0`、`CheckpointPending = false`；离开 `WAITING_DECISION` 必重置 `SuspendedFromPhase = "NONE"`；离开 `PAUSED` 或进入终态必重置 `PausedNextPhase = "NONE"`、`PausePending = false`。
     - **6 条精确单状态安全不变量（`func Inv_*(ctrl *ResearchPhaseGateCtrl) bool`）**：
       - `Inv_CheckpointPendingOnlyInCollection`：`Implies(ctrl.CheckpointPending, ctrl.Phase == "COLLECTION" || ctrl.Phase == "WAITING_DECISION" || ctrl.Phase == "PAUSED")`；
       - `Inv_CollectionBudgetRespected`：`ctrl.CollectionRounds <= 2` 且 `Implies(ctrl.PhaseMode == "RESEARCH_ONLY", ctrl.CollectionRounds == 0)`；
       - `Inv_FinalQCBudgetRespected`：`ctrl.FinalQCRounds <= 2` 且 `Implies(!ctrl.FinalQCEnabled, ctrl.FinalQCRounds == 0)`；
       - `Inv_TerminalImmutable`：`Implies(ctrl.TerminalPhase != "NONE", ctrl.Phase == ctrl.TerminalPhase && !ctrl.PausePending && ctrl.SuspendedFromPhase == "NONE" && ctrl.PausedNextPhase == "NONE")`；
       - `Inv_TriageOnlyFromFinalQC`：`Implies(ctrl.Phase == "REVISE_TRIAGE", ctrl.ReviseTriageEnabled && ctrl.FinalQCEnabled && ctrl.FinalQCRounds >= 1)`；
       - `Inv_SuspensionHygiene`：`(ctrl.Phase == "WAITING_DECISION") == (ctrl.SuspendedFromPhase != "NONE")` 且 `(ctrl.Phase == "PAUSED") == (ctrl.PausedNextPhase != "NONE")`。
  3. **真实 TLC 形式化测试与双负控（`internal/phasegate/gen/formal_test.go`，`//go:build formal`）**：
     - 正向测试以**只读方式**调用 `tlcrunner.SmartRunner` + `tlcrunner.LoadLock` 校验仓库已提交的 `verification/tla/generated/proofs.lock.json`（绝不在 `go test` 中改写仓库 lock 文件，100% 通过 `tools/formallock`）；
     - 2 个变异负控测试（在 `t.TempDir()` 中变异生成的 `ResearchPhaseGate.tla`：`TestFormal_ResearchPhaseGateNegativeControl_BudgetOverflow` 与 `TestFormal_ResearchPhaseGateNegativeControl_TerminalMutation`），断言真实 `Runner.Verify` 返回 `err == nil && res.ExitCode != 0` 且输出命中 `Invariant Inv_FinalQCBudgetRespected is violated` / `Invariant Inv_TerminalImmutable is violated`。
- **严禁触碰的禁区**：
  - 严禁修改存量 v1 `internal/workflow/state.go` 或 `internal/coordinator/coordinator.go`；
  - 严禁手改 `internal/phasegate/gen/*.gen.go`、`verification/tla/generated/*.{tla,cfg}` 或 `proofs.lock.json`；
  - 严禁在本片引入 Dapr Sidecar、LLM 调用或 `nib/session` 运行时耦合（留给 Stage 3）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/phasegate/domain/state.go` | 纯状态结构、配置校验、枚举与 `Apply*` 归约函数（`hookspurity` 100% 合规） |
| Create | `internal/phasegate/domain/state_test.go` | 覆盖全部 3 种 `PhaseMode`（含 `COLLECTION_ONLY` 耗尽预算）、`revise_triage` 开关、正交 `WAITING_DECISION`/`PAUSED`、`Cancel` 与 `TestPhaseGateDomain_Adversarial` 五探针测试 |
| Create | `contracts/actors/research_phase_gate_spec.go` | `runtime=memory` 模型规约、4 组精确 `//tla:bound` 与 6 条单状态 `Inv_*` 不变量 |
| Create | `internal/phasegate/gen/domain_iface.gen.go`、`internal/phasegate/gen/research_phase_gate_machine.gen.go` | `tools/specgen` 生成的 `nib/turnrt` 内存状态机（`package phasegate`，零手改） |
| Create | `internal/phasegate/gen/logic.go` | `package phasegate` 极薄纯适配层，委托 `internal/phasegate/domain`（受 `002` `hookspurity` 守护） |
| Create | `internal/phasegate/gen/machine_test.go` | `package phasegate` Tier-1 内存状态机驱动测试（含并发调用与快照恢复） |
| Create | `internal/phasegate/gen/formal_test.go` | `package phasegate` `//go:build formal` 只读 `proofs.lock.json` 校验 + 2 个 `t.TempDir()` 变异负控测试 |
| Create | `verification/tla/generated/ResearchPhaseGate.tla`、`ResearchPhaseGate.cfg`、`proofs.lock.json` | `tools/specgen --tla-out --verify --update-lock` 生成产物（零手改） |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **Tier-1 领域与生成状态机测试**：覆盖 `FULL`/`COLLECTION_ONLY`（含 `needs_more` 耗尽预算转 `COMPLETE`）/`RESEARCH_ONLY`、非法 `Start` 配置拒绝、第 `BatchSize` 条注册锁死、`Final QC` `revise` 在 `ReviseTriageEnabled = true/false` 下的全部路径、`WAITING_DECISION` 保留 `PausePending`、`PausePending` 遇 `COMPLETE` 优先落终态、`ResumeFromPause` 精确进入 `PausedNextPhase`、`Cancel` 从任意非终态抢占。
2. **`TestPhaseGateDomain_Adversarial`（5 探针）**：
   - Probe 1：`REVISE_TRIAGE`/`WAITING_DECISION`/`PAUSED` 态下交叉调用兄弟操作均确定性拒绝且不污染状态；
   - Probe 2：边界配额碰撞（`UnreviewedCount == BatchSize`、`CollectionRounds == MaxCollectionRounds`、`FinalQCRounds == MaxFinalQCRounds`）下仍允许 `AcceptCheckpoint`、`RequestPause`、`Cancel` 控制路径抢占；
   - Probe 3：快照序列化/反序列化后继续推进下一轮迁移，不变量持续成立；
   - Probe 4：非法输入/过期 `DecisionEpoch` 失败时状态完全回滚零脏写；
   - Probe 5：经 `internal/phasegate/gen` 真实生成的 `nib/turnrt` 构造入口走完 `IDLE -> COLLECTION -> COLLECTION_QC -> RESEARCH -> FINAL_QC -> REVISE_TRIAGE -> RESEARCH -> FINAL_QC -> COMPLETE`。
3. **Tier-3 形式化测试**：`go test -tags=formal -count=1 ./internal/phasegate/gen/...` 验证正例 `<= 100k` 态、只读 0s 锁命中与 2 个负控变异均触发 TLC `err == nil && res.ExitCode != 0`。

---

## 4. 验收门禁

1. `go run ./tools/hookspurity/cmd/hookspurity ./internal/phasegate/...` 零告警（实际扫描 `domain` 与 `gen/logic.go`）。
2. `go test -tags=formal -count=1 ./internal/phasegate/gen/...` 正负控全绿。
3. `go run ./scripts/check-go-quality.go --full --all-tla` 全 5 阶段绿灯退出码 `0`（Stage 5 验证 `ResearchPhaseGate` 漂移为 0 且命中 `proofs.lock.json`）。
