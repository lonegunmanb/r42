# `r42` v2.0.0 演进路线图

本路线图遵循 [constitution.md](../.specify/memory/constitution.md)（`v1.0.0`）、[architecture-contract.md](./architecture-contract.md)、[hcl-contract.md](./hcl-contract.md) 与 `.agents/skills/slice-sizing/SKILL.md`（**单片硬上限 `SWU <= 12`**）。

> **弹性排期与逐片对抗评审原则**：
> - `r42` v1.0.0 基线已封版打标 `v1.0.0`（`main@1944ae0`）。
> - 当前**已冻结并完成独立对抗评审（全部 `VERDICT: APPROVED`）`Stage 0`–`Stage 4` 共 37 个微切片**：
>   - `Stage 0`（`001`–`004`，4 片）
>   - `Stage 1`（`005`–`010`，6 片）
>   - `Stage 2`（`011a`–`016`，8 片）
>   - `Stage 3`（`017`–`024b`，12 片）
>   - `Stage 4`（`025`–`031`，7 片）
> - Stage 5 至 Stage 6 保留清晰的架构依赖序与范围边界，待 Stage 4 收官后再按 `SWU <= 12` 逐片冻结细化与独立评审。

---

## 一、 已冻结阶段蓝图（Frozen & Independently Reviewed）

1. **Stage 0（`001`–`004`，4 片 · 工程质量底座、`sofa/nib` 依赖接入与形式化工具链闭环）**：详见 [docs/stage0/README.md](./stage0/README.md)。
2. **Stage 1（`005`–`010`，6 片 · TLA+ 模型先行：四阶段研究状态机、四大控制面 Actor 与跨 Actor 联合证明）**：详见 [docs/stage1/README.md](./stage1/README.md)。
3. **Stage 2（`011a`–`016`，8 片 · HCL v2、多平台 `.r42/plugins.lock.json`、自包含 `.r42plan` v2、非阻塞 `applyeval` 与 `diverge`）**：详见 [docs/stage2/README.md](./stage2/README.md)。
4. **Stage 3（`017`–`024b`，12 片 · `r42 nib-executor` 数据面、Harness v2、宿主工具与 `nib/redact`、只读 Final QC + `revise_triage`、`Interact`、跨机检查点与 `r42.s3_folder.v1`）**：详见 [docs/stage3/README.md](./stage3/README.md)。
5. **Stage 4（`025`–`031`，7 片 · 双模式 `DaprActorHost` 宿主装配、AES-GCM 密钥介导、`r42` RelayBus、`RunActor <-> nib/client` 调度与 3 步终态确认、生命周期/`Diverge`/`RunStore` 同步及双模式等价性 E2E）**：详见 [docs/stage4/README.md](./stage4/README.md)。

---

## 二、 后续待细化阶段规划（Stage 5–6）

| 阶段 | 阶段主题 | 预估片数 | 核心里程碑与退出门禁 |
| :---: | :--- | :---: | :--- |
| **Stage 5** | **REST/SSE/WS API、CLI v2 与 v1 旧栈退役** | **6–8 片** | 全套管理与游标事件流 API（含 `0600 server.token`、`pause`/`resume`/`rerun`/`fork`/`diverge`/`delete`、`decisions`、`diary-messages`、`interact`、`secrets`、`workers`）；`cmd/r42` v2 CLI（`server`、客户端 `apply` + TUI/JSONL、`events watch` 等）；`morning`/`deep-research`/`secjury`/`chokepoint` 全量对齐核验后，按 `215a-c` 三步法彻底删除 v1 进程内旧调度栈。 |
| **Stage 6** | **MCP SEP-3415 生态互联与共享集群混沌总门禁** | **4–5 片** | Streamable HTTP `/mcp` + `r42 mcp stdio` + SEP-3415（`events/list|poll|stream`）+ Standard Webhooks 对接 `nerv`/`Cortex`；`sofa` + `r42` + `erya` 共享 `nib` 集群多租户/Toxiproxy/`versitygw` 混沌故障注入总验收。 |
