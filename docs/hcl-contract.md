# `r42` v2.0.0 HCL 语言块契约（Frozen Draft）

本文档记录经 `/grill-me` 确认的 **`r42` v2.0.0** HCL 语言块契约。配置文件后缀为 `*.r42.hcl`，变量文件为 `*.r42vars` / `*.auto.r42vars`，环境变量前缀为 `R42_VAR_`，所有块名与属性名严格使用 `lower_snake_case`，解析与无环 DAG 构建全部委托给 `github.com/lonegunmanb/golden`。

---

## 1. 离线 Plan 与正交默认推导规则（100% 兼容 v1 零声明配置）

1. **离线自包含 `.r42plan` 归档包**：
   - `r42 plan` 仅在 CLI 本机离线执行 `golden`（`AsHclBlocks` → `InitConfig` → `RunPlan`），生成自包含 `.r42plan` 归档包（含 `manifest.json`、冻结的 `plan.json`、可选 `.r42/plugins.lock.json` 与确定性权限 `bundle/` 静态资源目录）。服务端不提供远程建 Plan 接口。
   - 凭据统一推荐使用 `*_ref`（`api_key_ref` / `bearer_token_ref` / `env_refs` / `access_key_ref`），严禁将解析后的明文密钥写入 `.r42plan`、Actor 状态或事件流。
2. **三维度正交推导（`harness` / `sandbox` / `model_provider`）**：
   - **`harness`（外部 `nib.harness.v2` 插件，零内置特例）**：
     - Root Module 声明 **`0` 个** → 隐式绑定默认本机 `copilot` harness 插件（保障存量 v1 `.r42.hcl` 零改动可用）；
     - 声明 **`1` 个** → 自动作为全局默认绑定给省略 `harness` 的消费块；
     - 声明 **`≥ 2` 个** → 消费块必须显式指定 `harness = harness.<name>`。
   - **`sandbox`（容器/宿主运行环境）**：
     - Root Module 声明 **`0` 个** → 隐式等价于 `runtime = "host"`（`r42 server --dev` 开箱免 Docker 直跑；分布式集群遵循 `sofa` 双侧 `--allow-host-sandbox` 闸门，未授权时拒绝并在建 Run 前明确提示，直至配置容器 `sandbox` 块或集群显式放行）；
     - 声明 **`1` 个** → 自动作为全局默认；
     - 声明 **`≥ 2` 个** → 消费块必须显式指定 `sandbox = sandbox.<name>`。
   - **`model_provider`（模型推理端点与凭据）**：
     - 声明 **`0` 个** → 传空（使用所选 `harness` 默认认证）；
     - 声明 **`1` 个** → 自动绑定给省略 `model_provider` 的消费块（支持显式写 `model_provider = null` 豁免继承）；
     - 声明 **`≥ 2` 个** → 显式指定或写 `null`。
   - **子阶段异构覆盖**：`research` 块及其嵌套的 `collection` / `collection_qc` / `qc` 子阶段均可独立覆盖 `harness`、`model_provider` 与 `model`（例如 Researcher 用模型 A、Final QC 用模型 B 异构互审）。

---

## 2. 顶层块清单

### 2.1 完整保留的 v1 顶层块

- `variable "<name>"` / `locals` / `output "<name>"` / `module "<name>"`
- `model_provider "<name>"`（`openai` | `azure` | `anthropic`，`wire_api`、`transport`、`headers`、`*_ref`、`retry`）
- `s3_provider "<name>"` 与 `s3_folder "<name>"`（分布式下编译为 `r42.s3_folder.v1` DAG 节点，自动消费上游 `BlobStore` 归档并保留逆序回滚）
- `mcp_server "<name>"`（`http` / `stdio`、`tools`、`resources`、`timeout`）
- `go_tool "<name>"` 与 `external_tool "<name>"`（全部在宿主侧 `r42 nib-executor` 执行，返回批量结构化 `Issue`）
- `research "<kind>" "<name>"`（`static` / `dynamic`，支持 `phase_mode` = `full` | `collection_only` | `research_only`、内置 `r42_starlark`、`collection_qc`、`qc`）

### 2.2 v2.0.0 新增可选顶层块

- **`sandbox "<name>"`**（对齐 `sofa/docs/hcl-contract.md` §2.2）：
  - `runtime`：`"host"` | `"podman"` | `"docker"` | `"nerdctl"` | `"katacontainer"` | `"gvisor"`；
  - `image`（非 `host` 必填）、`network`（默认 `"bridge"`，可选 `"bridge"` | `"none"` | `"host"`；所有阶段统一遵守该设置）、`mount {}`、`resources { cpus, memory, device }`、`constraint {}`、`affinity {}`。
- **`harness "<name>"`**（对齐 `tflint` / `sofa` 插件安装机制）：
  - `source` + `version`（成对出现，`r42 init` 验签并锁定全平台 SHA-256 至 `.r42/plugins.lock.json`；两者均省略时走本地插件目录发现）、`signature`（`"auto"` | `"attestation"` | `"pgp"` | `"none"`）、`signing_key`、`env_refs`、`options`。

> **显式不引入的顶层块**：v2.0.0 不引入 `source` / `preserve` / `merge` / `trap` / `arbitrator` / `required_executors` 顶层块（`r42` 无 Git 分支合并，人机协作通过会话内 `r42_request_decision` 与 `diary-messages` 完成，执行器由集群运维静态挂载 `r42 nib-executor`）。

---

## 3. `research` 块 v2 增强字段

### 3.1 `qc { revise_triage {} }`（Final QC 降噪分诊块）

严格对齐 `sofa` Stage 13 (`221`–`223`) 语义，仅适用于 Final QC（`collection_qc` 不支持）：

```hcl
research "static" "deep_dive" {
  # ...
  qc {
    model_provider = model_provider.reviewer
    model          = "gpt-6.2-sol"
    max_rounds     = 4

    # 块存在即启用、省略即禁用（支持 dynamic "revise_triage" 条件开关，不支持 enabled 属性）
    revise_triage {
      model_provider    = model_provider.fast # 可选：继承顺序 revise_triage -> qc -> research
      model             = "deepseek-v4.1-flash"
      reasoning_effort  = "low"               # 可选
      timeout           = "60s"               # 默认 60s，范围 [5s, 5m]
      max_output_tokens = 2048                # 默认 2048，范围 [256, 16384]
    }
  }
}
```

- **继承与校验规则**：按 `revise_triage -> qc -> research` 继承；若 `qc { model_provider = null }` 显式清空且 `revise_triage` 未自带 `model_provider`，Plan/Apply 阶段直接报错。
- **只读 QC 约束**：v2 退役 Final QC 直接修改候选产物的 patch 工具；Final QC 仅输出结构化 `QCLedger`（`blocker` 必填触发依据、`nit` / `suggestion` 非阻塞），经 `revise_triage` 过滤后仍有 `blocker` 时打回 `Closed Research` 修复。

### 3.2 `ContextGovernor` 与调度调优可选属性

- `context_window`、`auto_compact_token_limit`、`read_only_call_cap`（可选，省略时使用 `nib/session` 稳健默认值，分别用于 80% 水位线跨会话事实账本交接与防只读死循环配额桶）。
- `tolerations = [...]`（可选，透传至 `nib` `ProcessRegistryActor` 污点容忍调度）。

---

## 4. `diverge` 节点级 HCL 覆写契约

支持 `GET /api/v1/runs/{run_id}/nodes/{node_id}/hcl` 导出可编辑 HCL（敏感字段以 `self.<attr>` 零明文占位）与 `POST .../diverge` 按 Terraform Override 规则（`merge` / `replace` 模式 + `self.*` 原属性引用，含 `self.qc.revise_triage`）派生新 `run_id`，自动克隆非重跑子图中已完成节点的 `BlobStore` 产物与阶段检查点。
