# 分片 012：HCL `qc { revise_triage {} }`、`ContextGovernor` 与 `tolerations` 契约

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、II、V）与 [docs/hcl-contract.md](../hcl-contract.md)（§3.1、§3.2、§4）。
> **所属阶段**：Stage 2（HCL v2、插件锁文件、自包含 `.r42plan` 与非阻塞求值 · 第 4 片）
> **前置依赖**：分片 `011b`、`011c`
> **工作量预算**：`C=3 (qc { revise_triage {} } 存在即启用块与两阶段继承校验 / ContextGovernor 三参数 / tolerations 污点容忍列表), B=1 (golden CustomDecode/ExpandDynamicBlocks 与 modulespec.ResearchPlan omitempty 快照透传边界), L=6 (触及 internal/research/spec 3746 + internal/module/spec 1431 > 4000 LOC，仅追加可选字段与校验), S=2 (两阶段 revise_triage->qc->research->Root 继承链与显式 null 拒收 / timeout-max_output_tokens-context_window-tolerations 边界校验), G=0 (纯 Go 单元测试与快照回归) => SWU=12`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在 `internal/research/spec` 与 `internal/module/spec` 中完整落地 `docs/hcl-contract.md` §3 定义的 `research` v2 增强字段（Final QC `revise_triage` 降噪分诊块、`ContextGovernor` 调优参数与 `tolerations` 调度容忍），全部采用 `omitempty` 快照编码确保零破坏存量 v1 配置：
  1. **`qc { revise_triage {} }` 块（严格对齐 `sofa` Stage 13 `221` 语义，仅限 Final QC）**：
     - **启用语义**：块存在即启用（`dynamic "revise_triage"` 在 `for_each` 为 Plan 期已知时经 `ResearchBlock.Decode` → `ExpandDynamicBlocks` 原生展开）、省略即禁用；最多 `1` 块；**在 `gohcl.DecodeBody` 之前做显式前置检查拒绝 `enabled` 属性**（返回清晰提示 `"revise_triage does not support enabled; omit the block to disable"`）；
     - **作用域隔离**：仅允许出现在 `qc {}` 下；静态 `CollectionQCBlock` 与动态 `collection_qc` 对象白名单**显式拒绝 `revise_triage`**；
     - **属性、引用校验与两阶段继承**：
       - `model_provider`：可选引用，**复用既有 `validateOptionalProviderReference`（校验 `kind == "provider"` 且 `address` 以 `"model_provider."` 为前缀）**；消费 `011b` 在 `Config`/`QCConfig` 及新增 `ReviseTriageConfig` 上的三态 `config.OptionalRef`（`RefUnset` / `RefExplicitNull` / `RefAddress`）：
         - **Phase 1（模块 Plan / `Config.Validate`）**：立即拒绝 (a) `revise_triage { model_provider = null }`、(b) `qc { model_provider = null }` 且 `revise_triage` 省略 `model_provider`、(c) `research { model_provider = null }` 且 `qc` 与 `revise_triage` 均省略 `model_provider`；**绝不在 Phase 1 拒绝“三层均省略（`RefUnset`）”**，避免误杀需在 Phase 2 继承 Root 唯一默认 `model_provider` 的子 `module`；
         - **Phase 2（Post-Root-Plan 收口与 Apply 期 `DynamicResearchPlan.Resolve`）**：按 `revise_triage → qc → research → Root 默认` 解析最终提供方并填充 `ResearchPlan.ReviseTriageProvider *provider.Config`；若最终仍为空（零提供方）则直接报错；
       - `model`：可选非空字符串，继承顺序 **`revise_triage` → `qc` → `research`**；
       - `reasoning_effort`：可选枚举 `"low"` | `"medium"` | `"high"`，**独立生效（省略时为空，不从 `qc`/`research` 继承）**；
       - `timeout`：可选 Go Duration 字符串，默认 `"60s"`，合法范围 `[5s, 5m]`，域层存 `time.Duration`、快照层以 **`TimeoutNanoseconds int64`** 持久化（对齐 `snapshot.go:53`，杜绝亚秒截断）；
       - `max_output_tokens`：可选正整数，默认 `2048`，合法范围 `[256, 16384]`；
     - **关键修复与延迟静态/导出对齐**：
       - 修复 `internal/research/spec/schema.go` `validateQCStringFields` 中 `retry` 分支提前 `return` 导致跳过兄弟 `revise_triage` 校验的缺陷；
       - 更新 `internal/research/spec/static_expression.go`：`researchAttributeNames` 与 `deferredStaticResearchValues` 加入 `context_window`/`auto_compact_token_limit`/`read_only_call_cap`/`tolerations`，`writeQCObject` 支持最多 1 个 `revise_triage` 块（拒 `enabled` 与多块）并输出 `revise_triage = { ... }` / `null`；
       - 更新 `ResearchBlock.Values()`、`qcBlockValues()`/`qcBlockType()` 与 `cloneConfig()`，以支持 `self.qc.revise_triage` 表达式导出（服务分片 `016` `diverge`）与深拷贝隔离。
  2. **`ContextGovernor` 调优属性与 `tolerations` 调度容忍（静态 & 动态 `research` 顶层可选字段）**：
     - `context_window`、`auto_compact_token_limit`、`read_only_call_cap`（均可选正整数 `> 0`，同时设置前两者时须满足 `auto_compact_token_limit < context_window`；省略保留 `0`）；
     - `tolerations`：因元素对象中 `operator`/`value` 可选且同列表可能为异构 tuple，**`ResearchBlock.Tolerations` 必须声明为 `cty.Value` (`hcl:"tolerations,optional"`)**，在 `toConfig` 与 `DecodeDynamicTask` 中手动解码并做键白名单校验（拒未知键）：`key string`（非空）、`operator string`（默认 `"Equal"`，枚举 `"Equal"` | `"Exists"`）、`value string`（`Equal` 必填非空，`Exists` 必须为空）、`effect string`（枚举 `"NoSchedule"` | `"PreferNoSchedule"` | `"NoExecute"`）。
  3. **快照结构归属与 Post-Root-Plan 透传（`internal/module/spec/snapshot.go`、`dynamic_snapshot.go`）**：
     - 沿用现有 `ResearchPlan` 架构归属：领域配置存放于 `ResearchPlan.Config`（`Config.QC.ReviseTriage`、`Config.ContextGovernor`、`Config.Tolerations`，不重复定义平行 `*Spec` 镜像类型），仅在 `ResearchPlan` 追加解析后的 `ReviseTriageProvider *provider.Config`（`omitempty`），同步更新 `researchSnapshot`、`ResearchPlan.Resolve()` 与 `DynamicResearchPlan.Resolve()`（Phase 1 延后零提供方报错，Phase 2 注入 Root 默认后完成校验与填充），并保持旧版 v1 快照零错误解码。
- **严禁触碰的禁区**：
  - 严禁在本片实现 `revise_triage` 运行时 LLM 调用、5-fence XML 转义或 `QCLedger` 解析（留给 Stage 3 分片 `020`）；
  - 严禁在本片实现 `ContextGovernor` 运行期 token 拦截或水位线交接（留给 Stage 3 分片 `018`）；
  - 严禁修改 `internal/executor` 中与本片无关的调度代码。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `internal/research/spec/schema.go` | 追加 `ReviseTriageBlock`/`ContextGovernor`/`Tolerations (cty.Value)`；修复 `validateQCStringFields` 提前返回并更新 `Values()`/`cloneConfig()` |
| Modify | `internal/research/spec/static_expression.go` | `researchAttributeNames`/`deferredStaticResearchValues` 追加新顶层属性；`writeQCObject` 支持 `revise_triage` 序列化与校验 |
| Modify | `internal/research/spec/config.go` | 在 `Config`/`QCConfig` 追加 `ReviseTriageConfig`/`ContextGovernorConfig`/`TolerationConfig` 与 Phase 1 范围/显式 `null` 校验 |
| Modify | `internal/research/spec/dynamic.go` | 在 `DecodeDynamicTask` 与 `dynamicQCBlocks` 接入新字段与白名单（`dynamicCollectionQCBlocks` 拒 `revise_triage`） |
| Modify | `internal/research/spec/schema_test.go` | 覆盖 `revise_triage` 静态/动态/延迟静态解码、`retry+revise_triage` 共存、`ContextGovernor` 与异构 tuple `tolerations` 单测 |
| Modify | `internal/module/spec/snapshot.go` | 在 `ResearchPlan`/`researchSnapshot`（`TimeoutNanoseconds`）、`Resolve()` 与 Post-Root-Plan 收口中透传新字段与 `ReviseTriageProvider` |
| Modify | `internal/module/spec/dynamic_snapshot.go` | 在 `DynamicResearchPlan.Resolve()` 落地 Phase 2 `ReviseTriageProvider` 解析、零提供方报错与新字段冻结 |
| Modify | `internal/module/spec/snapshot_test.go` | 补充新字段快照往返、子 `module` 继承 Root 默认 `ReviseTriageProvider` 与 v1 旧快照向后兼容单测 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **`revise_triage` 契约与两阶段继承测试（静态 + 动态 + 延迟静态）**：
   - `qc { revise_triage {} }` 存在即启用、省略即禁用；`dynamic "revise_triage"` 条件为空禁用、非空启用；写 `enabled = true` 返回专用诊断错误；写 `2` 个 `revise_triage` 块报错；`qc` 同时含 `retry {}` 与 `revise_triage {}` 时两者均被校验；
   - `collection_qc { revise_triage {} }`（静态与动态）均直接报错；
   - Phase 1：`revise_triage { model_provider = null }`、`qc { model_provider = null }` + 省略、`research { model_provider = null }` + 省略均立即报错；三层均省略在 Phase 1 放行；
   - Phase 2：子 `module` 三层均省略时自动继承 Root 唯一默认 `model_provider` 并填充 `ReviseTriageProvider`；Root 零提供方时报错；
   - 边界：`timeout = "5500ms"` 往返无亚秒精度丢失，`timeout = "4s"`/`"5m1s"` 报错；`max_output_tokens = 255`/`16385` 报错；`reasoning_effort` 省略时不继承 `qc.reasoning_effort`。
2. **`ContextGovernor` 与异构 `tolerations` 边界测试**：
   - `auto_compact_token_limit >= context_window` 报错；任一字段 `<= 0` 报错；
   - 同一个 `tolerations` 列表混排 `Equal`（含 `value`）与 `Exists`（省略 `value`）的异构 tuple 正常解码；含未知键或非法 `effect` 报错。
3. **快照往返与 v1 兼容测试**：
   - `EncodeResearchPlan` ↔ `DecodeResearchPlan`、`ResearchPlan.Resolve()` 与 `DynamicResearchPlan.Resolve()` 完整保留 `ReviseTriage`（含 `TimeoutNanoseconds`）、`ReviseTriageProvider`、`ContextGovernor`、`Tolerations`；旧版无此字段快照零错误解码。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/research/spec/... ./internal/module/... ./internal/executor/...` 全绿。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
