# 分片 011b：`internal/research/spec` v2 属性、`collection {}` 与三态 `null` 解码

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、II、V）与 [docs/hcl-contract.md](../hcl-contract.md)（§1、§2.2）。
> **所属阶段**：Stage 2（HCL v2、插件锁文件、自包含 `.r42plan` 与非阻塞求值 · 第 2 片，按包边界拆分为 `011b` 与 `011c`）
> **前置依赖**：分片 `011a`
> **工作量预算**：`C=2 (ResearchBlock/DynamicResearchBlock 新增 sandbox/harness/collection{} 与子块校验 / 三态 config.OptionalRef 解码与 Effective* 继承改造), B=1 (golden HclBlock().Attributes() 与 CustomDecode 边界), L=3 (仅触及 internal/research/spec 3746 LOC，零改动 executor/module/spec), S=2 (三态 RefUnset vs RefExplicitNull 跨 static/dynamic 与子阶段继承 / collection{} 与 v1 collection_model_provider 及 research_only 冲突校验), G=0 (纯 Go 单测与存量 v1 回归) => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：仅在 `internal/research/spec` 包内完成 `research`（静态 `ResearchBlock` 与动态 `DynamicResearchBlock`）的 v2 属性声明、嵌套 `collection {}` 块、三态 `config.OptionalRef` 解码与子阶段有效值推导（`internal/executor` 与 `internal/module/spec` 的注册和 Plan 后置装配留给分片 `011c`）：
  1. **静态与动态 `research` v2 属性与 `collection {}` 块（`schema.go`、`dynamic.go`）**：
     - **静态 `ResearchBlock`（`schema.go`，含 `(*ResearchBlock).Decode` `golden.CustomDecode` 路径）**：
       - 顶层追加可选引用属性 `sandbox`（经 `referenceIdentity` 校验 `kind == "sandbox"`）与 `harness`（`kind == "harness"`）；
       - 新增可选嵌套块 `collection {}`（最多 1 块，结构体 `CollectionBlock`，含可选 `harness`、`model_provider`、`model`），在 `validateNativeStringFields()` 追加 `case "collection":` 校验 `"model"` 字符串属性；
       - 既有 `CollectionQCBlock` 与 `QCBlock` 仅追加可选 `harness` 属性（**子块严禁声明 `sandbox`**）；
       - `ResearchBlock.Values()`、`qcBlockValues()`、`collectionQCBlockValues()` 及新增 `collectionBlockValues()` 同步导出 `sandbox`/`harness`/`collection` 供下游只读表达式引用；
     - **动态 `DynamicResearchBlock`（`dynamic.go`，`DecodeDynamicTask`）**：
       - `sandbox`、`harness`、`collection` 作为 `tasks` 列表内每个任务对象的可选字段（与既有 `model_provider`、`qc`、`collection_qc` 落点完全一致，而非 `DynamicResearchBlock` 块级属性）；
       - 在 `dynamicCollectionBlocks`（新增）、`dynamicQCBlocks`、`dynamicCollectionQCBlocks` 中强制执行字段白名单校验，**显式拒绝子块中出现 `sandbox` 或未知键**（杜绝静默忽略）；
       - `plannedDynamicTaskValue()` 同步导出 `sandbox`/`harness`/`collection` 属性；
     - **`collection {}` 冲突与 `phase_mode` 校验**：
       - 冲突判定基于属性存在性（`RefUnset` vs `RefExplicitNull`/`RefAddress`）：只要同一任务同时设置了 v1 扁平 `collection_model_provider`（含显式 `null`）与 `collection { model_provider = ... }`，立即返回清晰校验错误；
       - `collection {}` 在 `phase_mode == "full"` 与 `"collection_only"` 允许，在 `phase_mode == "research_only"` 下沿用既有 `collection_*` 规则直接拒绝。
  2. **三态 `config.OptionalRef` 解码与 `Effective*` 继承改造（`config.go`、`dynamic.go`）**：
     - 消除存量 `hasValue`（`config.go:820-822`）与 `dynamicOptionalValue`（`dynamic.go:349-355`）将显式 `model_provider = null` 折叠为 `unset` 的缺陷：
       - 静态解码依据 `HclBlock().Attributes()` 键存在性与 `cty.Value.IsNull()` 精确记录三态 `config.OptionalRef`（`RefUnset` / `RefExplicitNull` / `RefAddress`）；
       - 动态解码依据 `tasks` 元素对象的 `Type().HasAttribute(...)` 与 `IsNull()` 精确记录三态 `config.OptionalRef`；
     - 在 `Config`、`CollectionConfig`（新增）、`CollectionQCConfig`、`QCConfig` 上保存 `SandboxRef`（仅 `Config`）、`HarnessRef` 与 `ModelProviderRef`；
     - 改造 `EffectiveCollectionQC` 与 `EffectiveQC`（并新增 `EffectiveCollection`），委托 `config.ResolvePhaseOverride` 严格区分 `RefUnset`（继承父级 `research`）与 `RefExplicitNull`（显式豁免清零，绝不回退继承父级）。
- **严禁触碰的禁区**：
  - 严禁在本片修改 `internal/executor`、`internal/module/spec` 或 `internal/plan`（留给分片 `011c` 与 `014`）；
  - 严禁在本片实现 `qc { revise_triage {} }`、`ContextGovernor` 属性或 `tolerations`（留给分片 `012`）；
  - 严禁重构 `internal/research/spec` 中的无关 v1 逻辑。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `internal/research/spec/schema.go` | 为 `ResearchBlock`/`CollectionQCBlock`/`QCBlock` 追加 v2 属性、`CollectionBlock`、`validateNativeStringFields` 与 `Values()` 导出 |
| Modify | `internal/research/spec/config.go` | 接入 `CollectionConfig`、三态 `OptionalRef`、`collection{}` 冲突校验与 `Effective*` 继承推导 |
| Modify | `internal/research/spec/dynamic.go` | 为 `DecodeDynamicTask` 接入任务级 `sandbox`/`harness`/`collection`、子块白名单（拒 `sandbox`）与三态 `OptionalRef` |
| Modify | `internal/research/spec/schema_test.go` | 补充静态/动态三态 `unset` vs `explicit null`、`collection{}` 冲突、子块拒 `sandbox` 与 v1 零回归单测 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **静态 `ResearchBlock` 单测**：
   - `sandbox` / `harness` 引用 `kind` 校验（错传 `model_provider` 引用给 `sandbox` 报错）；
   - `collection { model_provider = ... }` 与 `collection_model_provider`（含 `= null`）共存报错；`phase_mode = "research_only"` 配 `collection {}` 报错；`collection`/`collection_qc`/`qc` 写 `sandbox` 报错；
   - `qc { model_provider = null }` 精确产生 `RefExplicitNull` 且 `EffectiveQC` 不回退继承 `research.model_provider`，省略时产生 `RefUnset` 且精确继承。
2. **动态 `DynamicResearchBlock` 单测**：
   - `tasks` 对象内设置 `sandbox`/`harness`/`collection`/`qc`/`collection_qc` 正确解码并导出到 `plannedDynamicTaskValue()`；
   - 动态 `qc = { sandbox = ... }` / `collection = { unknown = 1 }` 被子块白名单显式拒绝；
   - 动态 `qc = { model_provider = null }` 与省略 `model_provider` 精确区分。
3. **存量 v1 全量回归**：`go test -count=1 ./internal/research/spec/...` 全绿（含所有既有 v1 用例零改动通过）。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/research/spec/...` 全绿。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
