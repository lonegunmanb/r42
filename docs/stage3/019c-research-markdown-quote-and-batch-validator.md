# 分片 019c：Research Markdown 写工具、`r42_capture_quote` 与批量机械校验中间件

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V）、[AGENTS.md](../../AGENTS.md)（§4 Researcher 机械校验一次性全量返回与 Unicode 空白规范化）与 [docs/architecture-contract.md](../architecture-contract.md)（§3.1、§3.2）。
> **所属阶段**：Stage 3（`r42 nib-executor` 数据面：Harness v2、宿主工具、只读 Final QC + Triage、检查点与 S3 · 第 5 片，由原 `019b` 按 `SWU <= 12` 拆分）
> **前置依赖**：分片 `019a`、`019b`
> **工作量预算**：`C=3 (research 专属 r42_write_markdown/r42_patch_markdown 与 PurposeOutput+researchspec.ArtifactTypeFile 护栏 / r42_capture_quote 基于 QuoteRegistry.Resolve+Expand / WrapResearchTools 四步批量机械校验中间件与 tool_use 绑定), B=2 (internal/nibexec/tools.Registry + internal/{artifact,evidence,spec,research/spec} 公开 API 复用边界), L=1 (脱离 internal/cli/runtime_workflow_tools.go Research 工具约 1400 LOC 重建无 copilot-sdk 实现，零改写 internal/cli), S=3 (authorizedArtifactIDs + PurposeOutput + researchspec.ArtifactTypeFile 三重防误写证据 / 批量收集全部机械问题一次返回不短路 / Unicode 空白规范化与结构化精确校验不放宽), G=0 (纯 Go 单元测试与五探针对抗测试，零真实容器/LLM 依赖) => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在 **`internal/nibexec/tools/`** 中补齐 `research`（Closed Research）阶段专属工具与批量机械校验中间件，实现 `AGENTS.md` §4 要求的“机械问题全部在 Researcher 提交/终结工具中一次性全量返回，绝不推迟给 QC”：
  1. **Research 专属 Markdown 写工具与 `r42_capture_quote`（`internal/nibexec/tools/research_markdown.go`）**：
     - **`r42_write_markdown` 与 `r42_patch_markdown`（仅注册于 `research` 阶段，严禁暴露给 `collection_qc` 或 `final_qc`）**：
       - 三重能力守卫：入参 `artifact_id` 必须同时满足 (1) 位于当前任务动态授权解析器 `AuthorizedArtifactSet`（与 `019b` 共享，自动包含 `ListDirectoryFiles` 新发现的子文件 ID）内、(2) `registry.HasPurpose(id, artifact.PurposeOutput)`（**禁止覆写已授权的只读证据 artifact**）、(3) `record.Type == researchspec.ArtifactTypeFile`；
       - 通过 `mw, err := evidence.NewMarkdownWriter(workspace)` 执行 `mw.Write(record.Path, content)` 或 `mw.Patch(record.Path, expectedText, replacementText)`；
     - **`r42_capture_quote`（仅注册于 `research` 阶段）**：
       - 入参 `{quote_ref, before_lines, after_lines}`（缺省默认 `before_lines = 3`、`after_lines = 3`，显式传 `0` 予以尊重，合法范围 `[0, 20]`；`quote_ref` 由 `019b` 的 `r42_search_artifact`/`r42_search_artifacts` 铸造），先校验关联 `record.ArtifactID` 位于当前任务 `AuthorizedArtifactSet` 内，再调用 `QuoteRegistry.Resolve` + `QuoteRegistry.Expand` 返回展开上下文与规范化引用文本。
  2. **Researcher 四步批量机械校验中间件（`internal/nibexec/tools/research_validator.go`）**：
     - 提供显式强类型签名 `WrapResearchTools(handlers map[string]runtime.ToolHandler, toolUses []researchspec.ToolUse, workspace string, registry *artifact.Registry, quotes *evidence.QuoteRegistry, authSet *AuthorizedArtifactSet) map[string]runtime.ToolHandler`，在 `internal/nibexec/tools/registry.go` 中自动包裹 `research` 阶段的 `go_tool` 与终结工具，**严格按以下四步顺序执行**：
       1. **应用 `tool_use` 固定字段绑定**（最外层先执行，防止模型篡改受绑定参数，且使后续步骤识别受绑定的 `_r42_artifact_path` 输出 `artifact_id`）；
       2. **解析 `quote_ref` 并做任务级隔离校验**：调用 `QuoteRegistry.Resolve`，校验每个 `record.ArtifactID` 均属于当前任务 `authSet`（拦截兄弟任务 `quote_ref` 越权），并通过 `QuoteRecord.CanonicalMap()` 物化规范字段；
       3. **非短路全量机械校验（一次性收集全部问题至单个 `corespec.ToolResponse[any]{Accepted: false, Issues: issues}`）**：
          - `artifact_id` 白名单与存在性检查（对已绑定的 `_r42_artifact_path` 输出 `artifact_id` 豁免 `PurposeEvidence` 检查，拦截其余未知/未授权兄弟任务 ID）；
          - 禁用模型原始路径检查（拦截工具参数中任意非法/越出 `workspace` 的 `artifact_path`）；
          - 证据引用文本校验：按当前 `authSet` 实时构造 `evidence.NewArtifactEvidenceAccess`，调用 `ContainsNormalizedText(id, quote)`（仅规范化 Unicode 首尾/连续空格/换行/Tab 排版差异，**绝不放宽文字、标点、顺序**）；
          - 结构化字段精确校验：调用 `evidenceAccess.Source(id)` 精确匹配 `source`/`url`/`source_url`，并将 JSON Schema / 必填字段 / 枚举 / 证据状态 / `tool_use.Validations` 校验错误全部汇总至同一 `Issues` 切片；
       4. **仅当 `len(issues) == 0` 时**物化 `_r42_*_path` 并调用内层 `ToolHandler`；
     - 所有工具统一经 `019a` `RedactingToolHandler` 脱敏。
- **严禁触碰的禁区**：
  - 严禁导入或修改 `internal/cli`；
  - 严禁在 `collection_qc` 或 `final_qc` 阶段注册 `r42_write_markdown`、`r42_patch_markdown` 或 `r42_capture_quote`；
  - 严禁在本片实现 `QCLedger` 或 `revise_triage`（留给分片 `020`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/nibexec/tools/research_markdown.go` | `research` 专属 `r42_write_markdown`/`r42_patch_markdown`（三重守卫）与 `r42_capture_quote` |
| Create | `internal/nibexec/tools/research_validator.go` | `WrapResearchTools` 四步批量机械校验中间件（全量 `corespec.ToolResponse[any]` `Issues` 返回） |
| Create | `internal/nibexec/tools/research_tools_test.go` | 覆盖三重防误写守卫、`r42_capture_quote`、一次性多错返回、Unicode 空白校验与 5 探针对抗测试 |
| Modify | `internal/nibexec/tools/registry.go` | 在 `research` 阶段默认注册 `019c` 工具并挂载 `WrapResearchTools` 中间件 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **核心功能单测（`internal/nibexec/tools/research_tools_test.go`）**：
   - `r42_write_markdown` 与 `r42_patch_markdown` 对已授权 `PurposeOutput` + `researchspec.ArtifactTypeFile` 精准写改；在 `collection_qc` / `final_qc` 阶段工具清单中绝不出现；
   - `r42_search_artifact` 铸造 `quote_ref` → `r42_capture_quote` 验证缺省 `before_lines=3, after_lines=3`、显式 `0` 生效与越界 `[0, 20]` 拒收；
   - `WrapResearchTools` 同时输入“未知 `artifact_id` + 非法 `artifact_path` + 不匹配引用 + 错误 `source` URL”四类机械错误 → **单次调用同时返回 `corespec.ToolResponse[any]{Accepted: false}` 与全部 4 条 `Issues`**（不短路），且已绑定的 `_r42_artifact_path` 输出 `artifact_id` 不被误判为未知证据 ID。
2. **`TestResearchTools_Adversarial`（5 探针）**：
   - Probe 1：对已授权但属于 `PurposeEvidence`（只读证据）或 `researchspec.ArtifactTypeDirectory` 的 `artifact_id` 调用 `r42_write_markdown`/`r42_patch_markdown` → 显式拒绝且原证据文件字节未变；
   - Probe 2：对未在当前任务 `AuthorizedArtifactSet` 中的兄弟任务 `quote_ref` 调用 `r42_capture_quote` 或传入终结工具 → 均被显式拒绝；
   - Probe 3：证据文本含连续全角/半角空格与换行/Tab 差异时 `ContainsNormalizedText` 通过；改动 1 个标点或字母，或篡改 `source` URL 大小写/字符时精确报错；
   - Probe 4：`tool_use` 固定字段绑定优先执行——模型试图篡改受绑定的固定参数时在第 1 步即被覆盖/拒收；动态 `ListDirectoryFiles` 发现的新子文件 ID 同步通过校验；
   - Probe 5：`r42_patch_markdown` 失败或校验报错中含 Secret 明文 → 经 `RedactingToolHandler` 脱敏为 `"[redacted]"` 且 `goleak` 零泄漏。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/nibexec/...` 全绿且 `goleak` 零泄漏。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`（零 `internal/cli` 或 `sofa/internal` 导入）。
