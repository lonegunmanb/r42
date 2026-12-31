# 分片 010：跨 Actor 联合形式化证明（`Operator × Run` 与 `Run × nib TaskActor`）

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle III）与 [docs/architecture-contract.md](../architecture-contract.md)（§2.1、§2.2）。
> **所属阶段**：Stage 1（TLA+ 模型先行：四大控制面 Actor 与四阶段研究状态机 · 第 6 片 / Stage 1 收口片）
> **前置依赖**：分片 `005`–`009`
> **工作量预算**：`C=3 (Run × nib TaskActor controller_task compose 证明 / Operator × Run 全局控制联合 TLA-only 协议模型 / Stage 1 全量只读 proofs.lock.json 验收与双负控变异), B=2 (tools/specgen --compose 与 --spec 边界 + nib/tlcrunner/formallock 边界), L=0 (纯新增形式化规约与 formal 测试，零存量业务包改写), S=4 (3 步 AckTerminal 与 7 天 ResultHorizon/SubmitDeadline 逻辑时钟 / 异步旧 epoch 指令重放围栏 / 协作 PAUSING 期间排队 RESUME 被新 ESTOP 覆盖 / OperatorActor 有界崩溃与持久化意图重对账), G=2 (真实 TLC 跨 Actor 组合检验 + proofs.lock.json + --all-tla 全量验收) => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在 Stage 1 单体 Actor（`005`–`009`）全部完成形式化检验后，通过两条**跨 Actor 联合 TLA+ 协议证明**封死单 Actor 模型无法覆盖的分布式异步交错漏洞（乱序投递、陈旧指令重放、崩溃恢复重对账、3 步终态确认与 7 天 `RESULT_UNKNOWN` 边界），并完成 Stage 1 全量 `proofs.lock.json` 收口验收：
  1. **`Run × nib TaskActor` 组合证明（`//nib:compose` + `pattern=controller_task`）**：
     - 声明文件 `contracts/actors/run_task_compose.go`（位于真实 Go 包 `package actors`，必须通过 `go vet ./...` 与 `golangci-lint run`）：
       - 指令头：`//nib:compose name=RunTaskCluster pattern=controller_task specs=run_controller_participant.go,nib_task_participant.go`；
       - 有限模型参数与离散逻辑时钟（与 `nib/specgen` `ComposePatternControllerTask` 骨架严格对齐）：
         - `//tla:model_set Tasks = {t1, t2}`
         - `//tla:bound MaxTime = 8`
         - `//tla:bound MaxExecutions = 2`
         - `//tla:bound SubmitDeadline = 2`
         - `//tla:bound ResultHorizon = 7`
         - `//tla:logical_clock name=Now max=MaxTime`
       - 编译期绑定锚点结构体（对齐 `sofa/contracts/actors/merge_registry_compose.go` 做法，禁止使用 `any`）：声明 `type RunControllerBindings struct{}`（含 `SubmitTask()`, `AckTerminal()`, `CancelTask()` 空方法）与 `type NibTaskBindings struct{}`（含 `OnSubmitTask()`, `OnAckTerminal()`, `OnCancelTask()` 空方法），并定义 `func ComposeRunAndNibTask(c *actorspec.ClusterCtx, ctrl RunControllerBindings, task NibTaskBindings)`：
         - `actorspec.WireRPC(c, ctrl.SubmitTask, task.OnSubmitTask)`
         - `actorspec.WireRPC(c, ctrl.AckTerminal, task.OnAckTerminal)`
         - `actorspec.WireRPC(c, ctrl.CancelTask, task.OnCancelTask)`
         - `actorspec.WireOutbox(c, "TaskActor", "TASK_TO_CONTROLLER", "Controller", "OnTaskComplete")`
     - 两个极薄参与者声明文件（**刻意不使用 `*_spec.go` 后缀**，避免被 `scripts/verify-tla.go` 误当成独立 Actor 规约送入 `--spec`；`nib/specgen` `resolveComposeParticipants` 按 `specs=` 相对路径读取 `//sofa:actor type=...` 而不要求 `_spec.go` 后缀）：
       - `contracts/actors/run_controller_participant.go`：`//sofa:actor name=Controller type=Controller package=controller domain_type=ControllerDomain`
       - `contracts/actors/nib_task_participant.go`：`//sofa:actor name=Task type=TaskActor package=task domain_type=TaskDomain`
     - 生成命令：`go run ./tools/specgen/cmd/specgen --compose contracts/actors/run_task_compose.go --tla-out verification/tla/generated`（合并写入 `proofs.lock.json` 由 `go run ./scripts/verify-tla.go --update-lock` 统一完成），输出 `verification/tla/generated/RunTaskCluster.{tla,cfg}`（状态空间受 `MaxTime=8, MaxExecutions=2` 约束，TLC 验证 `< 15s`），证明 `TypeOK`、`ClusterInv_NoResurrectionAfterCancel` 与 `ClusterInv_NoDuplicateExecutionOnReauthorization`。
  2. **`Operator × Run` 全局控制联合协议证明（TLA-only 联合模型，对齐 `sofa` `operator_run_global_spec.go` 模式）**：
     - 注：`nib/specgen` 内置组合模式仅含 `owner_registry`/`task_registry`/`controller_task`/`task_worker`（无 `operator_run` 模板），因此 `architecture-contract.md` §2.1 所述的 `Operator × Run` 联合验证遵循 `sofa` 标准做法，以 TLA-only `--spec` 单文件联合规约实现；
     - 声明文件 `contracts/actors/operator_run_global_spec.go`：
       - 指令头：`//sofa:actor name=OperatorRunGlobal type=OperatorRunGlobalActor package=operatorrunglobal domain_type=OperatorRunGlobalDomain constructor=manual`（**仅输出 TLA+ 规约，不传入 `--go-out`，不生成生产 Go 包**）；
       - 精确有限模型参数（控制 TLC 状态图 `<= 80k` 态，验证 `< 20s`）：
         - `//tla:model_set Runs = {r1, r2}`
         - `//tla:bound MaxEpoch = 2`（匹配 `ReminderRequest.Epoch`）
         - `//tla:bound MaxGlobalEpoch = 3`、`//tla:bound MaxAppliedEpoch = 3`、`//tla:bound MaxQueuedResumeEpoch = 3`
         - `//tla:bound MaxOpIndexRev = 6`、`//tla:bound MaxCrashCount = 1`
       - `OperatorRunGlobalCtrl` 建模双方异步通道与有界故障：
         - `OperatorActor` 侧：`GlobalMode` (`NONE`/`PAUSED`/`ESTOP`)、`GlobalEpoch`、`PendingIntent[r]`、`OpIndex[r]`、`OpIndexRev[r]`、`CrashCount`、`AdmissionViolation`；
         - `RunActor` 侧：`RunStatus[r]`、`PauseSource[r]` (`NONE`/`MANUAL`/`GLOBAL`/`ESTOP`)、`AppliedEpoch[r]`、`QueuedResumeEpoch[r]`、`TerminalOutcome[r]`；
         - 异步投递与乱序重放槽：`OpToRunCmd[r]` + 保留旧槽 `PriorCmd[r]`（用于模拟陈旧 epoch 指令晚到重放）、`OutboxReport[r]` + 保留旧槽 `PriorOutbox[r]`（用于模拟旧修订号 `PAUSING` 上报晚于已结算 `PAUSED` 到达）；
       - 动作遵循 `nib/specgen` 全部语法约束（`actorspec.MapGet`/`MapSet`、无 `++`、无动作内闭包、`if / else if / else` 分支，弱公平性仅挂在内部 `reminder=` 投递/对账/结算动作上，外部控制与崩溃保持非公平）；
       - 关键安全不变量（单语句 `Inv_*`）：
         - `Inv_NoAdmissionUnderLock`：锁态下绝不准入新 Run；
         - `Inv_StaleReplayCannotRegressEpoch`：`AppliedEpoch[r] <= GlobalEpoch` 且重放 `PriorCmd` 不改变已应用更新 epoch 的 `RunStatus`；
         - `Inv_TerminalImmutableAcrossGlobalControl`：终态 Run 拒绝一切全局控制覆盖且保持精确 `TerminalOutcome`；
         - `Inv_IndexRevMonotonic`：旧 `PriorOutbox` 晚到绝不将 `OpIndex[r]` 从已结算态回退至 `PAUSING`；
         - `Inv_EStopSupersedesQueuedResume`：`ESTOP` 到达后清除并压制此前在 `PAUSING` 期间排队的 `QueuedResumeEpoch`。
     - 生成命令：`go run ./tools/specgen/cmd/specgen --spec contracts/actors/operator_run_global_spec.go --tla-out verification/tla/generated`（全 7 模型统一由 `go run ./scripts/verify-tla.go --update-lock` 校验并写入 `verification/tla/generated/proofs.lock.json`），输出 `verification/tla/generated/OperatorRunGlobal.{tla,cfg}`。
  3. **Stage 1 全量形式化收口验收测试（`verification/tla/stage1_compose_formal_test.go`，`//go:build formal`）**：
     - 正向只读校验：调用 `nib/tlcrunner`（`LoadLock`、`CheckDiskDrift`、`CheckDrift`）验证 `verification/tla/generated/proofs.lock.json` 覆盖 Stage 1 全部 **7 个** TLA+ 模型（`ResearchPhaseGate`、`Config`、`Operator`、`Run`、`EventJournal`、`RunTaskCluster`、`OperatorRunGlobal`）且零磁盘漂移（正向测试函数遵循 `tools/formallock` 静态规则，不绕过锁直跑 TLC）；
     - 2 个 `t.TempDir()` 变异负控（测试函数名显式包含 `NegativeControl` 以满足 `tools/formallock` 白名单，仅调用 `nib/tlcrunner.(*Runner).Verify`，不修改仓库文件）：
       - 负控 1（`TestRunTaskCluster_NegativeControl_LoseReceipt`）：在 `t.TempDir()` 拷贝的 `RunTaskCluster.cfg` 中将 `SPECIFICATION Spec` 切换为模板内置故障规约 `SPECIFICATION ControllerFaultySpec`（启用 `ControllerLoseTerminalReceipt(t)`，使未确认回执在 `ResultHorizon` 内丢失导致二次执行），断言 TLC 返回 `err == nil && res.ExitCode != 0` 且命中 `ClusterInv_NoDuplicateExecutionOnReauthorization` 违规；
       - 负控 2（`TestOperatorRunGlobal_NegativeControl_StaleReplay`）：在 `t.TempDir()` 拷贝中移除 `OperatorRunGlobal.tla` 陈旧指令 `PriorCmd` 的 `AppliedEpoch` 重放围栏（或移除锁态准入守卫），断言 TLC 返回 `err == nil && res.ExitCode != 0`。
- **严禁触碰的禁区**：
  - 严禁为 `RunTaskCluster` 或 `OperatorRunGlobal` 生成生产 Go Actor 代码（二者为纯协议级联合模型，生产 Actor 已由 `006`–`009` 各自独立生成）；
  - 严禁手改 `verification/tla/generated/*`；
  - 严禁在本片提前进入 Stage 2 HCL/Plan 改造或 Stage 4 控制面装配。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `contracts/actors/run_controller_participant.go` | `controller_task` 组合模型的 `Controller` 角色声明头（无 `_spec.go` 后缀） |
| Create | `contracts/actors/nib_task_participant.go` | `controller_task` 组合模型的 `TaskActor` 角色声明头（无 `_spec.go` 后缀） |
| Create | `contracts/actors/run_task_compose.go` | `//nib:compose name=RunTaskCluster pattern=controller_task` 编译期绑定结构体、拓扑连线与逻辑时钟规约 |
| Create | `contracts/actors/operator_run_global_spec.go` | `Operator × Run` TLA-only 联合控制协议规约与 5 条安全不变量 |
| Create | `verification/tla/stage1_compose_formal_test.go` | `//go:build formal` Stage 1 全 7 模型 `nib/tlcrunner` 只读锁校验与 2 个 `NegativeControl` 变异测试 |
| Create | `verification/tla/generated/RunTaskCluster.tla` | `tools/specgen --compose --tla-out` 生成的组合 TLA+ 规约（零手改） |
| Create | `verification/tla/generated/RunTaskCluster.cfg` | `tools/specgen --compose --tla-out` 生成的组合 TLC 配置（零手改） |
| Create | `verification/tla/generated/OperatorRunGlobal.tla` | `tools/specgen --spec --tla-out` 生成的联合 TLA+ 规约（零手改） |
| Create | `verification/tla/generated/OperatorRunGlobal.cfg` | `tools/specgen --spec --tla-out` 生成的联合 TLC 配置（零手改） |
| Update | `verification/tla/generated/proofs.lock.json` | 经 `scripts/verify-tla.go --update-lock` 统一更新全部 7 个 Stage 1 模型校验锁条目 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **组合规约解析与生成回归**：验证 `go vet ./contracts/actors/...` 编译通过、`tools/specgen --compose contracts/actors/run_task_compose.go` 与 `--spec contracts/actors/operator_run_global_spec.go` 确定性生成（连续运行两次 SHA-256 完全一致），且 `scripts/verify-tla.go` 仅发现 7 个合法模型（不误扫 `*_participant.go`），不产生任何多余 Go 文件。
2. **Stage 1 全 7 模型只读锁验收**：`go test -tags=formal -count=1 ./verification/tla/...` 通过 `nib/tlcrunner` `LoadLock`/`CheckDiskDrift`/`CheckDrift` 确认 `proofs.lock.json` 命中全部 7 个模型且零漂移。
3. **跨 Actor 双变异负控测试**：
   - `TestRunTaskCluster_NegativeControl_LoseReceipt`：在 `t.TempDir()` 将 `RunTaskCluster.cfg` 切换为 `SPECIFICATION ControllerFaultySpec`，断言 `Runner.Verify` 返回 `err == nil && res.ExitCode != 0`；
   - `TestOperatorRunGlobal_NegativeControl_StaleReplay`：在 `t.TempDir()` 对 `OperatorRunGlobal.tla` 注入移除陈旧 `PriorCmd` epoch 围栏的变异，断言 `Runner.Verify` 返回 `err == nil && res.ExitCode != 0`。

---

## 4. 验收门禁

1. `go test -tags=formal -count=1 ./verification/tla/... ./internal/phasegate/... ./internal/actor/gen/...` 全绿。
2. `go run ./scripts/check-go-quality.go --full --all-tla` 全 5 阶段绿灯退出码 `0`（Stage 1 全部 7 个 TLA+ 模型在 `SOFA_TLC_MAX_HEAP=1536m SOFA_TLC_WORKERS=2` 预算内全量验证通过）。
