# Stage 4 实施分片总览（Dapr 宿主装配与双模式 `nib` 调度闭环）

> **上位规范**：[.specify/memory/constitution.md](../../.specify/memory/constitution.md)、[docs/architecture-contract.md](../architecture-contract.md)、[docs/roadmap.md](../roadmap.md)。
> **前置阶段**：[Stage 0](../stage0/README.md)、[Stage 1](../stage1/README.md)、[Stage 2](../stage2/README.md)、[Stage 3](../stage3/README.md)

Stage 4 在 Stage 1 冻结的四大控制面 Actor（`ConfigActor`、`OperatorActor`、`EventJournalActor`、`RunActor`）、Stage 2 的 `.r42plan`/`applyeval`/`diverge` 与 Stage 3 的 `r42 nib-executor` 数据面之上，完成双模式 `DaprActorHost` 宿主装配、AES-GCM 密钥信封、`r42` RelayBus Outbox 投递、`RunActor <-> nib/client` 调度桥与 3 步 `AckTaskTerminal` 闭环、全生命周期控制与 `nib` `RunStore` 混合 DAG 拓扑同步，以及单机 `--dev`（共置 `r42` + `nib` + `nib/webui`）与集群 `--nib-endpoint` 双模式 100% 等价性 E2E 验收。

---

## 分片清单与依赖拓扑

| 分片 | 文档 | 唯一交付目标 | 工作量（SWU） | 独立评审 |
| :---: | :--- | :--- | :---: | :---: |
| **025** | [025-daprhost-dual-mode-bootstrap-and-crypto.md](025-daprhost-dual-mode-bootstrap-and-crypto.md) | 双模式 `r42` 品牌化 Dapr 组件清单（单机 `nameresolution.sqlite` `cleanupInterval=0s` / 集群 PG v2+Redis `secretKeyRef`）、强制 AAD `AESGCMKeyring` 与跨平台 `0600`+DACL `server.token` | `10`（M） | `APPROVED` |
| **026** | [026-config-actor-live-wiring-and-secret-mediation.md](026-config-actor-live-wiring-and-secret-mediation.md) | `ConfigActor` 补齐只读 `GetMode`、`internal/controlplane/configsvc` 双模式 Secret 介导（`ModeCluster` 零 `envLookup`）、规范 `v<N>` 编解码与三级变量门面 | `11`（M） | `APPROVED` |
| **027** | [027-operator-and-eventjournal-relay-wiring.md](027-operator-and-eventjournal-relay-wiring.md) | 绑定 `r42-pubsub` 的 `R42DaprRelayBus` 与三态去重收件箱、`JournalService` 门面与 72h TTL 清理循环、`OperatorService` 与 `AckOutbox → AckRunIntent` 异步对账结算 | `11`（M） | `APPROVED` |
| **028** | [028-run-actor-nib-client-dispatcher-bridge.md](028-run-actor-nib-client-dispatcher-bridge.md) | `RunActor <-> nib/client` 调度桥、`r42.research.v1`/`r42.s3_folder.v1` `TaskSpec` 与双门禁 `--allow-host-sandbox`、3 步 `AckTaskTerminal` 确认/崩溃续传、7 天 `RESULT_UNKNOWN` 与局部故障隔离/`fail_fast` | `11`（M） | `APPROVED` |
| **029** | [029-run-lifecycle-controls-and-runstore-sync.md](029-run-lifecycle-controls-and-runstore-sync.md) | `Pause`/`Resume`（双键 `DECISION_ANSWERED`）/`RerunNode` 级联缓存失效、`Fork`/`Diverge` 上游闭环校验与 Kahn 拓扑序零派发快进结算、`nib` `RunStore` 混合 DAG 拓扑同步 | `10`（M） | `APPROVED` |
| **030** | [030-dual-mode-dapr-host-and-webui-mount.md](030-dual-mode-dapr-host-and-webui-mount.md) | 四大 `r42` Actor 远端 Dapr Proxy、`RegisterR42Actors` 双钩子绑定、非覆写式 `SidecarSupervisor` 与双模式 `ControlPlaneHost`（`ModeDev` 共置 `r42+nib+webui` vs `ModeCluster` 纯远端） | `11`（M） | `APPROVED` |
| **031** | [031-stage4-dual-mode-equivalence-and-failover-e2e.md](031-stage4-dual-mode-equivalence-and-failover-e2e.md) | 基于 `SidecarSupervisor` 内存桩的 Stage 4 E2E 验收：双模式 100% 输出等价性与安全隔离、跨 Worker 删目录换机续跑 + 3 步确认崩溃恢复、全局 `PAUSE`/`RESUME`/`ESTOP` + `EventJournal` `gap` 与 `Diverge` | `11`（M） | `APPROVED` |

```mermaid
flowchart LR
    S025["025 Bootstrap & AES-GCM & Token"] --> S026["026 ConfigService & Secret Mediation"]
    S025 --> S027["027 RelayBus & Operator/Journal Svc"]
    S027 --> S028["028 RunActor <-> nib/client Bridge"]
    S028 --> S029["029 Lifecycle, Diverge & RunStore Sync"]
    S026 --> S030["030 Dual-Mode DaprHost & WebUI"]
    S027 --> S030
    S028 --> S030
    S029 --> S030
    S030 --> S031["031 Dual-Mode Equivalence & Failover E2E"]
```

---

## Stage 4 退出标准（Exit Criteria）

1. 单机 `--dev` 单 `DaprActorHost` 共置 `r42` 4 Actor + 嵌入式 `nib` 3 Actor + `nib/webui` + 本地 `BlobStore`，与分布式集群 `--nib-endpoint`（PG v2 + Redis `secretKeyRef`，零嵌入式 `nib/webui`、零宿主机 `os.Getenv` 回退）产出 100% 等价。
2. `internal/controlplane/...` 全量单测与 `internal/controlplane/e2e` 耗时 `< 10s`（零 `slow-test-allowlist.txt` 条目），`goleak` 零泄漏，零 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}` 导入。
3. `go run ./scripts/check-go-quality.go --full` 全 5 阶段绿灯退出码 `0`。
