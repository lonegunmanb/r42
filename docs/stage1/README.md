# Stage 1 实施分片总览（TLA+ 模型先行：四大控制面 Actor 与四阶段研究状态机）

> **上位规范**：[.specify/memory/constitution.md](../../.specify/memory/constitution.md)、[docs/architecture-contract.md](../architecture-contract.md)、[docs/roadmap.md](../roadmap.md)。
> **前置阶段**：[Stage 0（基础设施与形式化验证流水线）](../stage0/README.md)

Stage 1 严格践行 **Model-First（TLA+ 模型先行）**：在编写任何控制面 HTTP 路由、客户端 CLI 或执行器代码之前，先以 `contracts/actors/*_spec.go` 与 `*_compose.go` 冻结四阶段研究状态机与四大控制面 Dapr Actor 的协议规约，通过 `tools/specgen` 双端生成 Go 运行时代码与 TLA+ 规约，经真实 TLC 模型检验、正负控变异与 `proofs.lock.json` 锁文件验收后再进入下游阶段。

---

## 分片清单与依赖拓扑

| 分片 | 文档 | 唯一交付目标 | 工作量（SWU） | 独立评审 |
| :---: | :--- | :--- | :---: | :---: |
| **005** | [005-research-phase-gate-turnrt-and-tla.md](005-research-phase-gate-turnrt-and-tla.md) | 四阶段研究状态机（`Collection`→`Collection QC`→`Closed Research`→`Final QC`→`ReviseTriage`）纯核、`turnrt` 内存机与 TLA+ 证明 | `11`（M） | `APPROVED` |
| **006** | [006-config-actor-spec-and-tla.md](006-config-actor-spec-and-tla.md) | `ConfigActor("global")` 加密 Secret、双模式 `--dev`/集群 Fail-Closed 裁决与 `global>project>run` 三级变量 + Run 墓碑 TLA+ 证明 | `10`（M） | `APPROVED` |
| **007** | [007-operator-actor-spec-and-tla.md](007-operator-actor-spec-and-tla.md) | `OperatorActor("global")` 全局 `NONE/PAUSED/ESTOP`、单调 `GlobalEpoch`、锁态准入隔离与修订号单调目录 TLA+ 证明 | `11`（M） | `APPROVED` |
| **008** | [008-run-actor-spec-and-tla.md](008-run-actor-spec-and-tla.md) | `RunActor("<run_id>")` DAG 调度、默认局部故障隔离 vs `fail_fast`、`(Gen,Attempt)` 围栏、`AckNodeTerminal`、`Rerun` 与 `Diverge` 规划 TLA+ 证明 | `11`（M） | `APPROVED` |
| **009** | [009-event-journal-actor-spec-and-tla.md](009-event-journal-actor-spec-and-tla.md) | `EventJournalActor("global")` O(1) 控制面投影、有界环形与 `72h` TTL 驱逐、`EventID` 幂等去重与 `v1:<epoch>:<seq>` `gap` 围栏 TLA+ 证明 | `10`（M） | `APPROVED` |
| **010** | [010-cross-actor-compose-tla-proofs.md](010-cross-actor-compose-tla-proofs.md) | `Run × nib TaskActor`（`pattern=controller_task`）与 `Operator × Run` 跨 Actor 联合 TLA+ 协议证明及全 7 模型收口验收 | `11`（M） | `APPROVED` |

```mermaid
flowchart LR
    S0["Stage 0 (001-004)"] --> S005["005 ResearchPhaseGate"]
    S0 --> S006["006 ConfigActor"]
    S0 --> S007["007 OperatorActor"]
    S0 --> S008["008 RunActor"]
    S0 --> S009["009 EventJournalActor"]
    S005 --> S010["010 Cross-Actor Compose & 7-Model Lock Acceptance"]
    S006 --> S010
    S007 --> S010
    S008 --> S010
    S009 --> S010
```

---

## Stage 1 退出标准（Exit Criteria）

1. `contracts/actors/` 覆盖全部 7 个 TLA+ 模型（`ResearchPhaseGate`、`Config`、`Operator`、`Run`、`EventJournal`、`RunTaskCluster`、`OperatorRunGlobal`），全部生成产物在 `verification/tla/generated/` 下零手改且 `proofs.lock.json` 零漂移。
2. 全部 5 个纯域与适配包通过 `go run ./tools/hookspurity/cmd/hookspurity` 零告警，全部 `formal_test.go` 通过 `tools/formallock` 且双变异负控均触发 TLC `err == nil && res.ExitCode != 0`。
3. `go run ./scripts/check-go-quality.go --full --all-tla` 全 5 阶段绿灯退出码 `0`。
