# 分片 011c：`executor` 顶层块注册、Post-Root-Plan 默认装配与 `ResearchPlan` 快照冻结

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、II、V）与 [docs/hcl-contract.md](../hcl-contract.md)（§1、§2.2）。
> **所属阶段**：Stage 2（HCL v2、插件锁文件、自包含 `.r42plan` 与非阻塞求值 · 第 3 片，由原 `011` 按包边界拆分）
> **前置依赖**：分片 `011a`、`011b`
> **工作量预算**：`C=2 (internal/executor/golden_plan.go 顶层块注册与 Root 专属 post-root-plan 递归不可变 Plan 重建 / internal/module/spec 静态、延迟静态与动态快照冻结及 v1 兼容解码), B=2 (golden.Blocks[T] Root 目录采集边界 + internalplan.NewForRunWithTools 不可变重建边界), L=3 (触及 internal/executor 1282 + internal/module/spec 1431 = 2713 LOC, 1500-4000 区间), S=2 (Root 与多层子 module 跨模块两阶段解析防竞态 / 静态、延迟静态与动态三路径一致解析与 v1 缺省字段兼容), G=0 (纯 Go 端到端 Plan 回归测试，零 TLA+/容器 E2E) => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：将 `011a`（`sandbox`/`harness` 块与 `config.ResolveExecutionDefaults`）和 `011b`（`internal/research/spec` 三态引用）完整接入真实 `r42 plan` 编排与快照冻结链路，彻底消除 Root/子 `module` 的 DAG 顺序竞态与跨模块引用早败问题，并保持 v1 快照 100% 兼容：
  1. **顶层块注册与 `EvalContext` 正确性（`internal/executor/golden_plan.go`）**：
     - 在 `registerResearchBlocks()`（位于 `internal/executor/golden_plan.go`）中注册 `new(sandbox.SandboxBlock)` 与 `new(harness.HarnessBlock)`；
     - 因 `SandboxBlock` 与 `HarnessBlock` 实现 `golden.SingleValueBlock`（`Type() == ""`、`AddressLength() == 2`），`golden.BaseConfig.EvalContext()` 原生以 `sandbox.<name>` 与 `harness.<name>` 暴露其值；**严禁将其加入 `ResearchConfig.EvalContext()` 的 `golden.Valuable` `GetAttr("")` 解包循环**。
  2. **Root 专属 Post-Root-Plan 两阶段收口与不可变 `*internalplan.Plan` 递归重建（`internal/executor/research_config.go`）**：
     - **新增 `root bool` 标记**：在 `ResearchConfig` 上显式记录 `root bool`（于 `newSourceResearchConfig` 赋值），仅 Root 触发 Post-Root-Plan 默认收口；子 `module` 在 `PlanChildModule()` 中仅输出未收口快照，彻底杜绝子 `module` 提前以空目录误判默认或触发 DAG 无边竞态；
     - **阶段一（编码期容忍跨模块未解析引用）**：在 `EncodeResearchPlan` 与 `EncodeDynamicResearchPlan` 中，若目标 `model_provider`/`sandbox`/`harness` 地址不在当前 `child` 模块内，保留子模块局部声明（维持 v1 子模块本地 `model_provider` 兼容）并将未解析的外部引用地址暂存至快照，同时**延后 `EncodeDynamicResearchPlan` 在 `block.Tasks.IsWhollyKnown()` 下的立即 `Resolve()` 校验至阶段二收口执行**；
     - **阶段二（Root 完成后自底向上递归收口与不可变重建）**：在 `root.RunPlan()` 完全结束后的 `root.snapshotPlan()` / `savedPlan()` 中：
       1. 一次性从 Root 通过 `golden.Blocks[*sandbox.SandboxBlock](root)`、`golden.Blocks[*harness.HarnessBlock](root)`、`golden.Blocks[*provider.ModelProviderBlock](root)` 收集 `config.RootDefaultsCatalog` 及完整 `Sandboxes`/`Harnesses`/`Providers` 规格表（含隐式 `ImplicitHostSandboxSpec()` / `ImplicitCopilotHarnessSpec()`）；
       2. 递归遍历 Root 及多层嵌套子 `ModulePlan`（`root -> modA -> modB`）中全部 `Kind == "research"` 节点，**严格按 `strings.HasPrefix(node.Address, "research.dynamic.")` 分发**（`DynamicResearchPlan` vs `ResearchPlan`，严禁以 `Config.model == "<dynamic>"` 区分，避免误伤延迟静态节点）；
       3. 对静态节点执行 `config.ResolveExecutionDefaults` 与 `config.ResolvePhaseOverride`，按 Root 目录解析跨模块引用，同时填充 `ResearchPlan.Provider`/`CollectionProvider`/`QCProvider`/`CollectionQCProvider`（`*provider.Config`）与 `PhaseExecutionSpec`；对动态与延迟静态节点合并注入 Root `Providers`（保留子模块本地覆盖）、`Sandboxes`、`Harnesses` 与 `RootDefaultsCatalog`，并在 `Tasks.IsWhollyKnown()` 时于此执行最终 `Resolve()` 校验；
       4. 因 `*internalplan.Plan` 严格不可变，按节点重编码 `Config`（保留原敏感标记，且若新绑定的 Root `model_provider` 含敏感字段则施加 `corespec.MarkSensitive`），并自底向上通过 `internalplan.NewForRunWithTools(...)` 重建每个子 `ModulePlan` 与 Root `*internalplan.Plan`（同步更新 `planned.Modules[name].Saved` 与 `node.Module.Plan`）。
  3. **静态、延迟静态与动态快照扩展及 v1 兼容（`internal/module/spec/snapshot.go`、`dynamic_snapshot.go`）**：
     - `modulespec.ResearchPlan` 与 `researchSnapshot`（`snapshot.go`）新增 `omitempty` 字段：`Sandbox *sandbox.Spec`、`Harness *harness.Spec`、`CollectionPhase`/`CollectionQCPhase`/`QCPhase`（`*PhaseExecutionSpec{HarnessAddr, ModelProviderAddr, Model}`）、原始三态引用以及服务于延迟静态 `Expression != ""` 路径的 `RootDefaultsCatalog`/`Sandboxes`/`Harnesses`；同步更新 `ResearchPlan.Resolve()` 将三者与 `Providers` 转发给临时 `DynamicResearchPlan` 并将全部解析结果（含 `Sandbox`、`Harness`、三阶段 `PhaseExecutionSpec` 与 `*Provider`）回拷至 `ResearchPlan`；
     - `modulespec.DynamicResearchPlan` 与 `dynamicResearchSnapshot`（`dynamic_snapshot.go`）新增 `omitempty` 字段 `RootDefaultsCatalog`/`Sandboxes`/`Harnesses`，并在 `DynamicResearchPlan.Resolve(...)` 中执行 `config.ResolveExecutionDefaults`、`config.ResolvePhaseOverride` 与 `*Provider` 填充；
     - `DecodeResearchPlan` 与 `DecodeDynamicResearchPlan` 严格容忍旧版 v1 快照缺失上述 `omitempty` 键（反序列化零报错）。
- **严禁触碰的禁区**：
  - 严禁在本片修改 `internal/plan/model.go` 的顶层归档容器格式（留给分片 `014`）；
  - 严禁在本片实现 `revise_triage`、`ContextGovernor` 属性或 `r42 init` 插件锁文件（留给 `012`、`013`）；
  - 严禁在 `ResearchBlock.ExecuteDuringPlan()` 或 `PlanChildModule()` 内部偷读未完成的 Root 块列表。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `internal/executor/golden_plan.go` | 在 `registerResearchBlocks()` 注册 `SandboxBlock` 与 `HarnessBlock` |
| Modify | `internal/executor/research_config.go` | 新增 `ResearchConfig.root`，在 `snapshotPlan()`/`savedPlan()` 实施 Post-Root-Plan 递归收口与不可变 `NewForRunWithTools` 重建 |
| Create | `internal/executor/research_config_test.go` | 端到端 `r42 plan` 回归（v1 零声明、顺序无关性、多层子 `module` 继承与跨模块引用、敏感标记保持、`>=2` 报错） |
| Modify | `internal/module/spec/snapshot.go` | 扩展 `ResearchPlan`/`researchSnapshot` v2 `omitempty` 字段与 v1 兼容解码；新增收口应用与延迟静态 `Resolve()` 透传 |
| Modify | `internal/module/spec/dynamic_snapshot.go` | 扩展 `DynamicResearchPlan`/`dynamicResearchSnapshot` 携带 Root 目录/规格表，并在 `Resolve()` 落地默认解析与 `*Provider` 填充 |
| Create | `internal/module/spec/snapshot_test.go` | 静态、延迟静态与动态快照编解码往返、v1 旧快照向后兼容与 `Resolve()` 默认解析单测 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **端到端 `r42 plan` 装配回归（`internal/executor/research_config_test.go`）**：
   - **v1 零声明向后兼容**：不声明 `sandbox`/`harness` 块的存量 `.r42.hcl` 经 `NewResearchConfig` → `RunPlan` → `savedPlan` 后，每个静态/延迟静态/动态 `ResearchPlan` 均获得 `ImplicitHostSandboxSpec()` + `ImplicitCopilotHarnessSpec()`；
   - **DAG 无边声明顺序无关性**：将 `research` 与 `module` 块写在 `sandbox`/`harness`/`model_provider` 块之前（且无显式引用），断言 Post-Root-Plan 收口仍确定性绑定唯一 `1` 个默认块并填充 `ResearchPlan.*Provider`；
   - **多层嵌套子 `module`（`root -> modA -> modB`）与跨模块显式引用**：Root 声明 `1` 个 `sandbox`/`harness`/`model_provider` 时 `modB` 自动继承；Root 声明 `2` 个时，经模块输入变量传入 `sandbox.docker` / `model_provider.a` 正常解析（含 `corespec.MarkSensitive` 保留），未传入则明确报错；
   - **原生 `SingleValueBlock` 表达式引用**：验证 `sandbox.<name>.runtime` 与 `harness.<name>.signature` 在 `EvalContext` 中直接可用。
2. **快照往返与动态/延迟解析单测（`internal/module/spec/snapshot_test.go`）**：
   - `EncodeResearchPlan` ↔ `DecodeResearchPlan` 完整往返保留 `Sandbox`/`Harness`/`PhaseExecutionSpec`/`*Provider`；
   - 构造缺失全部 v2 键的纯 v1 JSON 快照，断言 `DecodeResearchPlan` 与 `DecodeDynamicResearchPlan` 零错误解码；
   - 延迟静态 `ResearchPlan.Resolve()` 与动态 `DynamicResearchPlan.Resolve()` 均正确继承 Root `Providers`/`Sandboxes`/`Harnesses` 且严格区分 `RefUnset` 与 `RefExplicitNull`。
3. **全量回归**：`go test -count=1 ./internal/sandbox/... ./internal/harness/... ./internal/config/... ./internal/research/spec/... ./internal/executor/... ./internal/module/...` 全绿。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/executor/... ./internal/module/... ./internal/research/spec/...` 全绿。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
