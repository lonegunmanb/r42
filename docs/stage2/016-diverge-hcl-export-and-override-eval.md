# 分片 016：`internal/diverge` 节点级 HCL 导出、Terraform Override 覆写与克隆子图规划

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、II、V）与 [docs/hcl-contract.md](../hcl-contract.md)（§4）。
> **所属阶段**：Stage 2（HCL v2、插件锁文件、自包含 `.r42plan` 与非阻塞求值 · 第 8 片 / Stage 2 收口片）
> **前置依赖**：分片 `011c`、`012`、`014`、`015`
> **工作量预算**：`C=3 (ExportNodeHCL 脱敏导出与 self.<attr> 占位 / EvaluateOverride merge-replace 覆写求值含 self.qc.revise_triage / 不可变 Plan 重建与 RerunAddrs-ClonedAddrs 子图划分), B=2 (internal/plan NewForRunWithTools 不可变重建边界 + internal/module/spec EncodeResearchPlanValue 与 internal/applyeval.PureFunctions 边界), L=1 (仅外科手术式触及 internal/module/spec 1431 LOC 属 500-1500 区间，导出重编码与 SensitiveAttrs 元数据), S=3 (merge 单例/标签块递归合并 vs replace 全量替换 / 逐属性 SensitiveAttrs 脱敏与旧粗粒度快照兜底 / RerunAddrs Kahn 拓扑闭包与 ClonedAddrs 划分), G=0 (纯 Go 单元测试与五探针对抗测试) => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在新建纯计算包 **`internal/diverge/`**（配合 `internal/module/spec/snapshot.go` 最小导出扩展）中实现 `r42` 节点级分支覆写引擎（供 Stage 5 `GET /api/v1/runs/{run_id}/nodes/{node_id}/hcl` 与 `POST .../diverge` 直接复用），实现零明文 `self.<attr>` HCL 导出、Terraform Override（`merge` / `replace`）求值（含 `self.qc.revise_triage`）以及非重跑子图只读克隆规划：
  1. **`internal/module/spec/snapshot.go` 最小单源契约扩展（消除 JSON 镜像重复与粗粒度敏感盲区）**：
     - 导出 `EncodeResearchPlanValue(plan ResearchPlan, sensitive bool) (cty.Value, error)`，使 `internal/diverge` 直接复用 `researchSnapshot` 单一真源重编码 `NodeSpec.Config`；
     - 在 `ResearchPlan` / `researchSnapshot` 新增 `omitempty` 字段 `SensitiveAttrs []string`（在 `EncodeResearchPlan` 中逐属性记录带敏感标记的属性名，如 `"prompt"`、`"system_prompt"`），并确保静态 `ResearchPlan` 在 `011c` Post-Root-Plan 收口时同步携带 Root 级只读符号目录（`Sandboxes`/`Harnesses`/`Providers` 及其符号地址 `sandbox.<name>`/`harness.<name>`/`model_provider.<name>`，与 `planned.Context()` 中的只读符号表互补）。
  2. **冻结数据结构、作用域边界与零明文 HCL 导出（`internal/diverge/types.go`、`export_hcl.go`）**：
     - **显式作用域边界（Stage 2）**：`ExportNodeHCL`、`EvaluateOverride` 与 `ComputeDivergeSubgraph` 严格限定于 **Root 级静态 `research` 节点**（对 `module.*` 嵌套子模块地址、动态 `research.dynamic.*`、`s3_folder` 与 `module` 节点返回清晰错误，嵌套子模块 diverge 延后至后续阶段）；
     - 冻结公开类型：`OverrideMode`（`OverrideModeMerge = "merge"`、`OverrideModeReplace = "replace"`）、`ParseOverrideMode`（空串默认 `merge`）、`Diagnostic{Severity, Summary, Detail, Line, Col}`、`AvailableSymbols{Sandboxes, Harnesses, ModelProviders, Tools, MCPServers []string}`、`ExportedNodeHCL{NodeAddr, HCL, MaskedAttrs []string, AvailableSymbols}`、`DivergeResult{UpdatedPlan *plan.Plan, RerunAddrs []string, ClonedAddrs []string, Diagnostics []Diagnostic}`；
     - `ExportNodeHCL(planned *plan.Plan, nodeAddr string) (ExportedNodeHCL, error)`：
       - 从 `planned.Nodes()` 定位目标节点，经 `modulespec.DecodeResearchPlan(node.Config)` 读取配置，并按符号地址（`sandbox.<name>`、`harness.<name>`、`model_provider.<name>`，含子阶段覆盖）而非原始凭据结构体通过 `hclwrite` 渲染可编辑 HCL（`research "static" "<name>" { ... }`）；
       - **逐属性零明文脱敏与旧快照兜底**：对 `ResearchPlan.SensitiveAttrs` 命中的每个属性一律渲染为 `self.<attr>` 并记入 `MaskedAttrs`；若遇到旧版粗粒度敏感快照（`corespec.IsSensitive(payload) == true` 且 `SensitiveAttrs` 为空），按确定性兜底规则将全部敏感潜在文本字段（`prompt`、`system_prompt`）一律脱敏为 `self.<attr>`，**绝不在导出文本中泄漏任何敏感明文**；
       - 从 `planned.Context()`、`planned.Tools()` 与 `ResearchPlan` 目录汇总 `AvailableSymbols`。
  3. **只读 `self` 求值上下文、Terraform Override 合并与子图划分（`eval_context.go`、`merge_eval.go`、`clone_plan.go`）**：
     - **`internal/diverge/eval_context.go`**：构建 `hcl.EvalContext`——仅绑定 **`applyeval.PureFunctions("")`**（零宿主磁盘 I/O、零壁钟），从 `planned.Context()` 与 `ResearchPlan` 目录注入 `sandbox.*`/`harness.*`/`model_provider.*` 只读对象，并构建只读 `self` `cty.ObjectVal`（完整暴露 `self.sandbox`、`self.harness`、`self.model_provider`、`self.model`、`self.prompt`、`self.collection`、`self.collection_qc`、`self.qc` 及 **`self.qc.revise_triage`**、`self.tolerations` 等，对 `SensitiveAttrs` 挂 `corespec.MarkSensitive`）；
     - **`internal/diverge/merge_eval.go`**：`EvaluateOverride(planned *plan.Plan, nodeAddr string, overrideHCL string, mode OverrideMode) (DivergeResult, error)`：
       - **返回契约**：所有 HCL 语法、结构、契约或校验失败均返回 `(DivergeResult{Diagnostics: diags}, err)`（非空 `err` 包装首条诊断摘要 + 完整结构化 `Diagnostics`）；
       - **顶层与 DAG 不可变守卫**：`overrideHCL` 必须且仅能包含 **1 个**顶层 `research` 块（禁止额外块或游离顶层属性），且块类型/标签严格匹配 `nodeAddr`；显式拒绝 `depends_on`/`for_each`/`count` 元参数修改（返回结构化 `Diagnostic`，保证 `NodeSpec.Dependencies` 不变）；
       - **`merge` 模式语义**：顶层属性按名覆写；单例嵌套块 `{collection, collection_qc, qc, retry, revise_triage, policy, starlark}`（含 `qc.retry` 与 `collection_qc.retry`）**按属性递归合并**；带标签嵌套块 `{artifact, import_artifact, tool_use}` 按标签名替换同名块或新增标签块，保留未提及标签块；（按 `hcl-contract.md` §3.1 无 `enabled` 属性，若需关闭已启用的 `revise_triage` 使用 `replace` 模式）；
       - **`replace` 模式语义**：以 `overrideHCL` 整体替换目标节点体（仍可通过 `self.<attr>` 引用原敏感字段）；
       - 合并/替换后执行完整 `researchspec.Config` + `modulespec.ResearchPlan` 校验（含分片 `011b`/`012` 全部规则），调用 `modulespec.EncodeResearchPlanValue(...)` 重编码 `NodeSpec.Config`（保留敏感标记）并经 `plan.NewForRunWithTools(...)` 重建不可变 `UpdatedPlan`；
     - **`internal/diverge/clone_plan.go`**：`ComputeDivergeSubgraph(planned *plan.Plan, targetAddrs []string) (rerunAddrs []string, clonedAddrs []string, err error)`：
       - 对 `targetAddrs` 去重并校验非空且全部存在于 `planned.Nodes()`（空切片或未知地址返回清晰错误）；
       - 计算 `targetAddrs` 及其全部传递下游节点，**按 Kahn 拓扑序（同层按字典序破平）输出 `RerunAddrs`**；其余上游与无依赖兄弟节点**按字典序输出 `ClonedAddrs`**。
- **严禁触碰的禁区**：
  - 严禁在本片实现 Stage 5 HTTP REST Handler（`GET .../hcl`、`POST .../diverge`）或 Stage 4/5 `RunActor` 派生调用；
  - 严禁在 `internal/diverge` 中读取宿主磁盘、绕过 `applyeval.PureFunctions` 或私自复制 `researchSnapshot` 私有 JSON 结构体；
  - 严禁在 `internal/diverge` 中原地修改入参 `planned *plan.Plan`。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `internal/module/spec/snapshot.go` | 导出 `EncodeResearchPlanValue`；在 `ResearchPlan`/`researchSnapshot` 新增 `SensitiveAttrs` 与静态符号目录字段 |
| Create | `internal/diverge/types.go` | `OverrideMode`、`Diagnostic`、`AvailableSymbols`、`ExportedNodeHCL` 与 `DivergeResult` 值类型 |
| Create | `internal/diverge/export_hcl.go` | `ExportNodeHCL` 确定性 `hclwrite` 渲染与逐属性 `SensitiveAttrs`/旧快照兜底 `self.<attr>` 零明文脱敏 |
| Create | `internal/diverge/eval_context.go` | 只读 `self` `cty.ObjectVal`（含 `self.qc.revise_triage`）构造与 `PureFunctions`/符号目录上下文装配 |
| Create | `internal/diverge/merge_eval.go` | `EvaluateOverride`（`merge`/`replace` 合并、元参数拦截、校验与不可变 `NewForRunWithTools` 重建） |
| Create | `internal/diverge/clone_plan.go` | `ComputeDivergeSubgraph` Kahn 拓扑序（字典序破平）`RerunAddrs` 与字典序 `ClonedAddrs` 计算 |
| Create | `internal/diverge/diverge_test.go` | 覆盖 HCL 导出脱敏、`merge`/`replace` 覆写、`self.qc.revise_triage` 与 5 探针对抗测试 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **导出与覆写单测（`internal/diverge/diverge_test.go`）**：
   - `ExportNodeHCL` 导出文本可被 `hclsyntax.ParseConfig` 零错误解析，符号引用渲染为 `sandbox.<name>`/`harness.<name>`/`model_provider.<name>`，敏感属性（`SensitiveAttrs` 与旧粗粒度快照兜底）渲染为 `self.<attr>` 且导出文本**绝不包含**敏感明文；
   - `merge` 模式仅覆写 `qc { max_rounds = 6 }` 时保留原 `qc.model`、`qc.revise_triage` 与顶层 `prompt`；仅覆写 `qc { revise_triage { model = "fast-v2" } }` 时保留 `self.qc.revise_triage.timeout`；同名 `artifact` 按标签替换且未提及标签保留；
   - `replace` 模式整块替换并通过 `prompt = self.prompt` 无损复用敏感原值，且可借省略 `revise_triage {}` 关闭分诊；
   - `ComputeDivergeSubgraph` 对 `A -> B -> C` 与并行 `D` 在目标 `B` 下精确输出 Kahn 拓扑序 `RerunAddrs = [B, C]`、字典序 `ClonedAddrs = [A, D]`，空目标或未知地址报错。
2. **`TestDiverge_Adversarial`（5 探针）**：
   - Probe 1：`overrideHCL` 修改块标签、包含 2 个顶层块或修改 `depends_on`/`for_each`/`count` → 返回非空 `err` 且填充结构化 `Diagnostics`；
   - Probe 2：`overrideHCL` 调用 `file("/etc/passwd")` 或 `cwd()` → 被 `applyeval.PureFunctions` 拒绝；
   - Probe 3：`merge` 覆写将 `qc { model_provider = null }` 置空而保留 `revise_triage {}` 且未指定 `revise_triage.model_provider` → 触发分片 `012` 规则返回非空 `err` + `Diagnostics`；
   - Probe 4：对原 `planned *plan.Plan` 执行 `EvaluateOverride` 后，原 `planned` 字节未受任何原地污染，且新 `UpdatedPlan` 完整保留敏感标记；
   - Probe 5：传入 `module.sub.research.static.a` 或 `s3_folder.out` → 返回清晰作用域错误；多次重复调用 `ExportNodeHCL` 与 `ComputeDivergeSubgraph` 输出 100% 确定性。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/diverge/... ./internal/module/...` 全绿（全部导出符号被测试覆盖，通过 `deadcode -test`）。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`（Stage 2 全部 9 个分片 `011a`–`016` 完整闭环）。
