# Stage 3 实施分片总览（`r42 nib-executor` 数据面：Harness v2、宿主工具、只读 Final QC + Triage、检查点与 S3）

> **上位规范**：[.specify/memory/constitution.md](../../.specify/memory/constitution.md)、[docs/architecture-contract.md](../architecture-contract.md)、[docs/roadmap.md](../roadmap.md)。
> **前置阶段**：[Stage 0](../stage0/README.md)、[Stage 1](../stage1/README.md)、[Stage 2](../stage2/README.md)

Stage 3 在单一交付二进制 `cmd/r42` 内落地隐藏子命令 `r42 nib-executor`（`nib.executor.v1` v2 本地 UDS/TCP gRPC 服务），实现 100% 外部 `nib.harness.v2` AutoMTLS 会话执行、宿主侧 Typed Tools 与 `nib/redact` 三路脱敏、严格只读 Final QC `QCLedger` + 零容器 `revise_triage`、会话内 `r42_request_decision` + `DrainDecisions` + 纯只读流式 `Interact`、跨 Worker `BlobStore` 阶段检查点、`research.*.path` 只读物化与 `r42.s3_folder.v1` 逆序版本回滚，并通过零容器环回 gRPC 全链路 E2E 收口。

---

## 分片清单与依赖拓扑

| 分片 | 文档 | 唯一交付目标 | 工作量（SWU） | 独立评审 |
| :---: | :--- | :--- | :---: | :---: |
| **017** | [017-nib-executor-subcmd-and-schema-handshake.md](017-nib-executor-subcmd-and-schema-handshake.md) | `cmd/r42` 隐藏 `r42 nib-executor` 子命令、v2 gRPC 监听、四阶段 `ExecutorSchema` 握手与活跃执行分发骨架 | `8`（S） | `APPROVED` |
| **018** | [018-harness-v2-turngate-and-context-governor-runner.md](018-harness-v2-turngate-and-context-governor-runner.md) | `r42.research.v1` 执行器骨架、`nib.harness.v2` AutoMTLS、`ResearchPhaseGateActor` + `nib/session.RunGenericPhase` 与装饰器逻辑闭卷 | `10`（M） | `APPROVED` |
| **019a** | [019a-host-tool-adapters-and-nib-redact.md](019a-host-tool-adapters-and-nib-redact.md) | 复用 `nib/redact` 三路/8 KiB 流式脱敏、四类 `internal/tool/*` 宿主适配、`r42_read_document` 只读收口与任务级 `HostToolRegistry` | `10`（M） | `APPROVED` |
| **019b** | [019b-protocol-evidence-and-qc-projection-tools.md](019b-protocol-evidence-and-qc-projection-tools.md) | Collection 5 协议工具 + `batch=10` 闸门、`r42_collection_qc_verdict` 与任务级 `authorizedArtifactIDs` 只读 QC 投影工具 | `9`（M） | `APPROVED` |
| **019c** | [019c-research-markdown-quote-and-batch-validator.md](019c-research-markdown-quote-and-batch-validator.md) | Research 专属 `r42_write_markdown`/`r42_patch_markdown`（三重守卫）、`r42_capture_quote` 与四步批量机械校验中间件 | `9`（M） | `APPROVED` |
| **020** | [020-readonly-final-qc-ledger-and-revise-triage.md](020-readonly-final-qc-ledger-and-revise-triage.md) | 严格只读 `QCLedger`（`r42_submit_final_qc`）、轻量 `internal/llmclient`（三协议 + `llmproxy.Endpoint` UDS）与零容器 `revise_triage` + `r42.qc.verdict` | `10`（M） | `APPROVED` |
| **021a** | [021a-decision-and-interjection-wiring.md](021a-decision-and-interjection-wiring.md) | 复用 `nib/session.NewRequestDecisionTool` 落地 `r42_request_decision`、`TaskStatusWaitingHuman` 双键恢复与 `RuntimeService.DrainDecisions` 纠偏 | `7`（S） | `APPROVED` |
| **021b** | [021b-readonly-streaming-interact-sidecar.md](021b-readonly-streaming-interact-sidecar.md) | 严格纯只读流式 `Interact` 问答侧车（`ask`/`get`/`reset`、`ForkFromSessionID` + 只读快照回退、双层禁写与 `PurgeTask`） | `7`（S） | `APPROVED` |
| **022** | [022-phase-handoff-blob-checkpoints-and-failover.md](022-phase-handoff-blob-checkpoints-and-failover.md) | 阶段交接 `PhaseCheckpoint`、`PutArtifact`/`GetArtifact`/`SaveCheckpoint`、`artifact.Snapshot` 相对路径重基与跨 Worker 续跑 | `10`（M） | `APPROVED` |
| **023** | [023-upstream-path-materialization-and-s3-folder-executor.md](023-upstream-path-materialization-and-s3-folder-executor.md) | 终态 `final-workspace` 归档、工作区外下游 `research.*.path` 只读物化与 `r42.s3_folder.v1`（复用 `internal/s3` 逆序版本回滚） | `10`（M） | `APPROVED` |
| **024a** | [024a-stage3-e2e-harness-and-core-lifecycle.md](024a-stage3-e2e-harness-and-core-lifecycle.md) | `nibexec.ServerOptions`/`ServeListener` 导出缝、内存 `RuntimeServiceServer` 枢纽与 E2E 场景 1–3（四阶段+Triage / 跨 Worker 故障切换 / `WAITING_HUMAN` 恢复） | `10`（M） | `APPROVED` |
| **024b** | [024b-stage3-e2e-interact-materialize-and-s3.md](024b-stage3-e2e-interact-materialize-and-s3.md) | E2E 场景 4–6（只读流式 `Interact` / 自包含上游物化与防递归归档 / `r42.s3_folder.v1` `PrepareHostHelper` 与逆序回滚）及 Stage 3 收口 | `11`（M） | `APPROVED` |

```mermaid
flowchart LR
    S017["017 nib-executor & Handshake"] --> S018["018 Harness v2 & TurnGate"]
    S018 --> S019a["019a Host Tools & nib/redact"]
    S019a --> S019b["019b Collection & QC Projection"]
    S019b --> S019c["019c Research MD & Batch Validator"]
    S019b --> S020["020 QCLedger & revise_triage"]
    S019b --> S021a["021a Decision & DrainDecisions"]
    S021a --> S021b["021b Readonly Interact Sidecar"]
    S021a --> S022["022 Blob Checkpoints & Failover"]
    S022 --> S023["023 Materialize & s3_folder.v1"]
    S019c --> S024a["024a E2E Scenarios 1-3"]
    S020 --> S024a
    S022 --> S024a
    S021b --> S024b["024b E2E Scenarios 4-6"]
    S023 --> S024b
    S024a --> S024b
```

---

## Stage 3 退出标准（Exit Criteria）

1. 单一二进制 `cmd/r42` 提供隐藏 `r42 nib-executor`，100% 通过 `nib.harness.v2` 外部插件运行，零 `internal/copilot`、零 `internal/cli` 反向依赖、零 `sofa/{internal,cmd,tools,pkg}` 导入。
2. `internal/nibexec/e2e` 全部 6 大自包含 `t.Parallel()` E2E 场景总耗时 `< 10s`（零 `slow-test-allowlist.txt` 条目）且 `goleak.VerifyTestMain(m)` 零泄漏。
3. `go run ./scripts/check-go-quality.go --full` 全 5 阶段绿灯退出码 `0`。
