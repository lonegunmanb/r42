# `r42` v2.0.0 分布式架构、形式化验证与统一控制面契约（Frozen Draft）

本文档固化经 5 轮 `/grill-me` 逐分支确认的 **`r42` v2.0.0** 系统骨架契约，涵盖：**Dapr Actor 与 Building Blocks 拓扑、`sofa/nib` 底座直接复用边界、单二进制 `cmd/r42`（含 `r42 nib-executor`）分发约定、四阶段研究 + `revise_triage` 读写分离闭环、阶段交接级跨机续跑、`research.*.path` 零凭据 Blob 物化与 `s3_folder` 任务化、统一管理 API / MCP SEP-3415 与 `nib/webui` 直接复用策略**。

---

## 1. 架构定位与底座复用边界（直接复用 `sofa/nib`）

- **单机与分布式纯 Client-Server 同构**：v2.0.0 彻底移除 v1 进程内直跑执行栈，统一通过 `r42 server` 提供控制面，所有执行均经 `nib/client` 下沉至 `nib` 分布式工作面：
  - **单机模式（`r42 server --dev`）**：在单一 `DaprActorHost` 内共置托管 `r42` 控制面四大 Actor 与内嵌 `nib` 三大 Actor（`TaskActor`、`ProcessRegistryActor`、`DependencyGateActor`）及内置 Worker，共享唯一 `actorStateStore: "true"`（`state.sqlite` + `cleanupInterval=0s`）、`pubsub.in-memory`、本地文件 `BlobStore`，自动生成 `0600 <state-dir>/server.token` 并挂载 `nib/webui`。
  - **共享集群模式（`r42 server --nib-endpoint <url>`）**：`r42` 控制面独立运行于 `state.postgresql` v2 + `pubsub.redis` + S3 兼容 `BlobStore`，以 `OwnerRef.Namespace = "r42"` 向共享 `nib` 集群（与 `sofa`、`nerv`、`erya` 共用 Worker 虚拟机池）派发任务。
- **直接复用 `nib` L0–L2 基础库（零重复造轮子）**：
  - `r42` 直接 import `github.com/lonegunmanb/sofa/nib/...`（含 `brand`、`model`、`protocol`、`redact`、`blob`、`checkpoint`、`daprhost`、`actor/relay`、`actorrt`、`actorspec`、`specgen`、`tlcrunner`、`turnrt`、`session`、`harness`、`llmproxy`、`tool/gotool`、`pkg/nibexecutor/v1`、`client`、`webui`）。
  - **硬性依赖防火墙**：`r42`（含所有测试）严禁导入 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}`；待未来 `nib` 物理拆仓为 `github.com/lonegunmanb/nib` 时，仅需调整 `go.mod` 与 import 路径。
- **唯一交付二进制 `cmd/r42`**：
  - `cmd/` 下仅保留 `cmd/r42`；内部开发与形式化工具（`tools/specgen`、`tools/hookspurity`、`tools/slowtest`、`tools/formallock`、`tools/deadcodecheck`）严格归入 `tools/`。
  - 共享 `nib` 集群侧通过隐藏子命令 **`r42 nib-executor`**（跳过客户端 `--server`/`R42_*` 预检，监听 `NIB_EXECUTOR_ENDPOINT` 提供 `nib.executor.v1` v2 gRPC 服务）挂载；运维侧通过薄包装脚本（`exec r42 nib-executor "$@"`）传给 `nib worker --executor-plugin`。

---

## 2. Dapr Building Blocks 与四大模型先行 Actor 拓扑

```mermaid
flowchart TB
    CLI["r42 CLI (cmd/r42)<br/>init / plan / apply / server / events watch / mcp stdio"]
    NERV["nerv / Cortex<br/>REST / SSE / MCP SEP-3415 & Standard Webhooks"]
    NIB_UI["nib/webui (直接复用/挂载)<br/>按 ExecutorSchema 渲染 DAG / 四阶段 / Decision / Interact"]

    subgraph CP["r42 控制面 (Dapr Sidecar + TLA+ 模型先行短回合 Actor)"]
        API["REST + SSE + WebSocket + MCP (/api/v1/* + /mcp)<br/>0600 server.token / Bearer 鉴权"]
        CFG["ConfigActor('global')<br/>加密 Secret + global/project/run 三级变量<br/>(--dev 未登记回退 os.Getenv; 集群 Fail-Closed)"]
        OP["OperatorActor('global')<br/>Run 目录索引 / 全局 Pause & E-Stop 栅栏 / 冷启动恢复"]
        RUN["RunActor(run_id)<br/>.r42plan 引用 / <10ms 非阻塞延迟求值 / dynamic 首次固化<br/>默认故障局部隔离 / AckTaskTerminal 三步铁律 / rerun & diverge"]
        JNL["EventJournalActor('global')<br/>环形持久化 / 幂等去重 / 单调 Cursor & Epoch Gap 围栏"]
    end

    subgraph NIB["nib 工作面 (单机内嵌或 --nib-endpoint 共享集群)"]
        NIB_SRV["nib Server (TaskActor / ProcessRegistryActor / DependencyGateActor / RunStore)"]
        NIB_WKR["nib Worker 池 (TaskSandboxManager / LLMProxy / PresignedHTTPBlobStore)"]
    end

    subgraph EXEC["r42 nib-executor (nib.executor.v1 v2 + ExecutorSchema)"]
        RES_EXEC["r42.research.v1<br/>ResearchPhaseGate + nib.harness.v2 + TurnGate + ContextGovernor<br/>宿主侧 typed tools / QCLedger / revise_triage / Interact / 阶段 Checkpoint"]
        S3_EXEC["r42.s3_folder.v1<br/>从 Presigned BlobStore 流式上传外部 S3/OSS + 逆序版本回滚"]
    end

    CLI <--> API
    NERV <--> API
    API --> CFG & OP & RUN
    API <--> JNL
    OP --> RUN
    RUN -.->|"RelayBus Outbox"| JNL
    RUN <-->|"nib/client (Namespace='r42')"| NIB_SRV
    NIB_UI <--> NIB_SRV
    NIB_SRV <--> NIB_WKR
    NIB_WKR <-->|"本机 UDS gRPC"| RES_EXEC & S3_EXEC
```

### 2.1 四大控制面 Actor 职责（全部 `contracts/actors/*_spec.go` TLA+ 模型先行）

| Actor | Actor ID | 核心持久状态与形式化不变量 |
| :--- | :--- | :--- |
| **`ConfigActor`** | `"global"` | 托管加密 Secret（`r42 secret set/list/delete`）与三级输入变量（`global` / `project` / `run`，供 `fork` 与零明文 `.r42plan` 使用）。集群模式严格 Fail-Closed；单机 `--dev` 模式在某 `*_ref` 未登记时回退读取 `r42 server` 进程 `os.Getenv`。 |
| **`OperatorActor`** | `"global"` | 维护全量 `run_id` 索引投影、全局 `PAUSE` / `ESTOP` 单调 `GlobalEpoch` 栅栏与冷启动恢复入口；与 `RunActor` 经 `--compose` 联合证明旧指令重放免疫与终态不可逆。 |
| **`RunActor`** | `<run_id>` | 持有不可变 `.r42plan` Blob 引用、DAG 节点状态表、动态 `for_each` 首次固化列表；毫秒级非阻塞单步求值延迟表达式（绝不阻塞在 `golden.RunApply`）；**默认故障局部隔离**（单节点 `FAILED` 仅阻塞其传递下游，无依赖并行兄弟分支继续跑完并落盘，支持可选 `--fail-fast`）；执行 `AckTaskTerminal` 三步铁律（先挂自有 `ArtifactPin` → 落盘终态 → 发 ACK，7 天超期标 `RESULT_UNKNOWN` 严禁自动重跑）；驱动协作/立即 `pause`、双键 `resume`、`rerun`、`fork`、`diverge`，并将混合拓扑同步至 `nib` `RunStore`。 |
| **`EventJournalActor`** | `"global"` | 汇总各 Actor `RelayBus Outbox` 投递的事件（`r42.run.*`、`r42.unit.*`、`r42.phase.*`、`r42.qc.verdict` 等），提供幂等去重、单调 `cursor` 与 `JournalEpoch` `gap` 围栏，统一供给 `r42 events watch`、SSE/WS、MCP SEP-3415 与 Standard Webhooks。 |

### 2.2 Dapr Building Blocks 分工

| Building Block | 单机 `--dev` | 分布式集群 | 核心用途 |
| :--- | :--- | :--- | :--- |
| **Actors & Reminders (`scheduler`)** | 内嵌 `scheduler` + `daprd` | 共享 Placement + Scheduler | 四大业务 Actor（单机共置 `nib` 三大 Actor），全部遵循写前预挂持久 Reminder 与 Turn 锁内注销 |
| **State Store** | `state.sqlite`（`cleanupInterval=0s`） | `state.postgresql` v2 | 单键原子 `PersistedEnvelope{Control, Domain, Outbox, NextOutboxSeq}` |
| **Pub/Sub** | `pubsub.in-memory` | `pubsub.redis` | 配合 Actor 持久化 `RelayBus Outbox` 投递跨 Actor 唤醒与实时事件 |
| **Secret Store** | 本地加密文件 `r42-secrets` | 集群 Secret Store | 保管 `ConfigActor` 加密主密钥与控制面凭据 |
| **Service Invocation** | Loopback + 双随机 Token | 节点间鉴权 RPC | Actor 间与内部组件受控调用 |

---

## 3. 执行器插件（`r42 nib-executor`）、四阶段状态机与 `revise_triage`

### 3.1 `r42.research.v1`：严格读写分离 + `revise_triage` + 防失忆

1. **形式化四阶段状态机（`ResearchPhaseGate`，基于 `nib/turnrt` + TLA+）**：
   - `Collection` ↔ `Collection QC` → `Closed Research` ↔ `Final QC` → `Complete`，同步纳入 `batch=10` `checkpoint_pending` 回复锁死、协议修复上限、协作式 `Pause` 交卷（`r42_pause`）与会话内 `r42_request_decision` 挂起。
2. **严格只读 `Final QC` + `sofa` 同款 `qc { revise_triage {} }`**：
   - **退役 Final QC 直接改产物能力**：Final QC 回归纯只读语义审计（仅持只读快照/候选产物投影工具，禁用 Shell/PowerShell/写工具），机械校验 100% 留在 Researcher 侧 typed tool。
   - **结构化 `QCLedger`**：支持 `blocker`（必填具体语义/证据触发依据）与非阻塞 `nit` / `suggestion`；0 个 open `blocker` 时禁止判 `revise`。
   - **零容器单轮 `revise_triage`**：当 Final QC 判 `revise` 且配置了 `qc { revise_triage {} }` 时，在 `r42 nib-executor` 宿主侧通过轻量纯文本 `internal/llmclient`（兼容 OpenAI responses/completions、Azure、Anthropic，支持 UDS `llmproxy` 与直连代理，5 段 XML 围栏防 prompt injection）审核每条 `blocker`：
     - 父 `ctx.Err() != nil`（中止/立即暂停）时立即返回 `ctx.Err()`；
     - 子超时/HTTP 错/畸形 JSON 时 **Fail-Open** 保留全部 `blocker` 并打告警；
     - 若全部 `blocker` 被降级为 `nit`，立即改判 **`revise -> pass`** 并记录 `original_decision="revise"`、`triaged_downgrades`、`triage_downgraded_ids` 发射单条权威 `r42.qc.verdict` 事件；
     - 若仍剩 `≥ 1` 条 `blocker`，仅携带剩余 `blocker` 打回 **`Closed Research`**，由 Researcher 通过 `r42_patch_markdown` / typed tools 定点修复。`Collection QC` 暂不加 `revise_triage`。
3. **AgentHarness 与防失忆治理**：
   - 统一通过 `nib.harness.v2`（RSA-4096 AutoMTLS）驱动外部 Harness 插件，直接复用 `nib/session` 的 **`TurnGate`** 与 Stage 12b **`ContextGovernor`**（`SnapshotReadDedup`、只读配额桶、80% 水位线结构化事实账本跨新会话交接）。
   - 沙箱网络统一遵循用户 `sandbox.network` 配置（不强制覆写 `network="none"`），闭卷由阶段工具裁剪与 `PreToolUseCheck` 强制门禁保障；所有 `r42_*` 协议工具、`r42_starlark`、`go_tool` 均在宿主侧 `r42 nib-executor` 运行。

### 3.2 阶段交接级跨机续跑、跨机 `path` 物化与 `r42.s3_folder.v1`

- **阶段交接级检查点（Phase-Handoff Failover）**：在每次已接受的 `Collection` 批次 Checkpoint、`Collection QC` 裁决、`Research` 交卷与 `Final QC` 轮次结束时，将 `coordinator.Checkpoint`（阶段游标、已注册快照元数据、候选结果与未决 `QCLedger`）连同工作区归档写入 `nib` Checkpoint 与零凭据 `PresignedHTTPBlobStore`（端到端 SHA-256 校验）。Worker 宕机换机后，新 Worker 直接拉取最新阶段检查点并从 `NextPhase` 起新 Harness 会话续跑，不重复消耗已完成阶段 Token。
- **跨机器 `research.*.path` 自动物化**：每个 `research` 单元终态将其工作区与声明产物打包存入 `BlobStore`；下游任何引用了上游 `research.<kind>.<name>.path` 或产物的单元，在目标 Worker 启动前自动将上游 Blob 只读物化到逻辑工作区路径，保持 v1 HCL 引用 100% 兼容。
- **`r42.s3_folder.v1` 任务**：`s3_folder` 作为标准 DAG 节点提交给 `nib`，由 `r42 nib-executor` 从 `PresignedHTTPBlobStore` 流式读取并上传至目标 AWS S3 / 阿里云 OSS，完整保留 v1 失败即停与按对象版本逆序回滚语义。

---

## 4. 人机协同、只读旁路 `Interact`、统一 API 与 `nib/webui`

1. **人机协同与旁路问答严格二分（零 `trap` / `arbitrator` 块）**：
   - **写入型引导**：会话内 `r42_request_decision` 工具（等待回答期间释放 Worker 槽位，遵守 `nib` `DECISION_ANSWERED` 双键恢复栅栏）+ 运营侧 `POST .../diary-messages` 留言插话（在下次工具调用前注入主会话，可选 `wait_for_confirmation`）。
   - **纯只读旁路 `Interact`**：通过 `nib.executor.v1` v2 `Interact` 双向流（`channel = collection | researcher | qc`，`method = ask | get | reset`）提供零污染只读提问——底层 Harness 支持原生 session fork（如 `codex`/`claude`）时走只读 fork，不支持时挂载只读工作区快照起旁路问答会话。
2. **统一控制面 API 与生态协同**：
   - **REST + SSE + WS**：覆盖 `runs`（上传 `.r42plan`、列表/详情、`pause` [协作 `grace_seconds` / `immediate`]、`resume`、`rerun`、`fork`、`diverge`、`delete`）、`units/{id}`（含 `hcl` 导出、`diary-messages`、`interact`）、`decisions`、`secrets`、`workers` 与 `events` 游标流；未配置 `--auth-token` 时本地自动生成/复用 `0600 <state-dir>/server.token`。
   - **MCP Server + SEP-3415**：提供 Streamable HTTP `/mcp` 与 `r42 mcp stdio`，内置 SEP-3415（`events/list` / `poll` / `stream`）与 Standard Webhooks 供 `nerv` `signal` 与 `Cortex` 直接编排；与 `erya` 保持通过标准 `mcp_server` / typed tools 解耦。
   - **WebUI 直接复用 `nib/webui`**：`r42 nib-executor` 在 `Handshake` 上报 `collection` / `collection_qc` / `research` / `final_qc` 四阶段 `ExecutorSchema`，`RunActor` 同步 `RunRef` 混合拓扑至 `nib` `RunStore`；单机 `--dev` 直接挂载 `nib/webui`，集群模式直接使用 `nib` 集群看板，v2.0.0 不单独维护 `r42/web` 前端。
