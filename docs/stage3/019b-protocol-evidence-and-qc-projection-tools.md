# 分片 019b：Collection 协议工具与不透明 `artifact_id` 只读 QC 投影工具

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V）、[AGENTS.md](../../AGENTS.md)（§4 大体积 QC 只读投影）与 [docs/architecture-contract.md](../architecture-contract.md)（§3.1、§3.2）。
> **所属阶段**：Stage 3（`r42 nib-executor` 数据面：Harness v2、宿主工具、只读 Final QC + Triage、检查点与 S3 · 第 4 片，按 `SWU <= 12` 拆分出 `019b` 与 `019c`）
> **前置依赖**：分片 `019a`
> **工作量预算**：`C=3 (Collection 5 协议工具与 AcquisitionGate/RetainToolResult 包装 / Collection QC r42_collection_qc_verdict 与状态交接 / 不透明 artifact_id 7 只读投影工具 + r42_qc_expand_quote + QCLedgerSubmitter 扩展缝), B=2 (internal/nibexec/tools.ProtocolToolProvider + internal/{collection,artifact,evidence} 公开 API 复用边界), L=1 (脱离 internal/cli/runtime_workflow_tools.go Collection/QC 约 1300 LOC 未导出绑定重建宿主实现，零改写 internal/cli), S=3 (BeginCollectionToolCall-CollectionToolGate-AcquisitionGate 闸门 / 按任务隔离 authorizedArtifactIDs 白名单与 os.OpenRoot 防逃逸 / UTF-8 有界分页与 final_qc 零写工具隔离), G=0 (纯 Go 单元测试与五探针对抗测试，零真实容器/LLM 依赖) => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在 **`internal/nibexec/tools/`** 中落地 Collection / Collection QC 协议工具与全阶段共享的不透明 `artifact_id` 只读投影工具（Research 阶段的 `r42_write_markdown`/`r42_patch_markdown`、`r42_capture_quote` 与批量机械校验中间件拆分至分片 `019c`）：
  1. **Collection 与 Collection QC 协议工具（`internal/nibexec/tools/collection_protocol.go`）**：
     - 直接复用 `internal/collection` 导出 API（`collection.Context`、`BeginCollectionToolCall`、`CollectionToolGate`、`CollectionRoundGate`、`AcquisitionGate`、`NewInformationNeedsHandler`、`NewRegisterHandler`、`NewCheckpointHandler`、`ValidateQCAssessments`、`ApplyQCAssessments`）与 `internal/artifact.Registry`：
       - **`collection` 阶段 5 协议工具**：`r42_set_information_needs`、`r42_read_information_needs`、`r42_register_artifact`、`r42_save_artifact`（通过 `collection.Context.AllowsArtifactPath` 校验目标路径并调用 `mw, err := evidence.NewMarkdownWriter(workspace)` + `mw.WriteNew(...)` 独占创建、再调 `RegisterHandler.Register`，当 `State.CheckpointPending()` 为真时返回 `next_action: "r42_collection_checkpoint"`）、`r42_collection_checkpoint`（持久化 `CheckpointOutput.NeedDispositions` 供后续 `collection_qc` 消费）；
       - **采集工具包装与闸门接入缝**：在 `registry.go` 提供 `WrapCollectionAcquisitionTools` 包装 `collection` 阶段宿主采集工具（`go_tool`/`external_tool` 等）与 `PreToolUseHook`：执行前强制调用 `BeginCollectionToolCall()` / `CollectionToolGate()` / `CollectionRoundGate()` 与 `AcquisitionGate.Acquire()`（在 `r42_set_information_needs` 冻结前或达 `batch = 10` 未交检查点时拒绝采集），执行成功后调用 `artifact.Registry.RetainToolResult` 留存结果供 `r42_register_artifact` 按 `source_tool_call_id` 登记；
       - **`collection_qc` 阶段**：暴露只读 `artifact_id` 投影工具 + **`r42_read_information_needs`**（满足 `ValidateQCAssessments` 缺省提示契约）+ **`r42_collection_qc_verdict`**（读取 `r42_collection_checkpoint` 留存的 `NeedDispositions` 与 `State.CollectionLimitExhausted()`，调用 `ValidateQCAssessments` + `ApplyQCAssessments` 并向阶段驱动器回报结构化结论）。
  2. **按任务隔离的不透明 `artifact_id` 只读投影工具（`internal/nibexec/tools/qc_projection.go`）**：
     - **任务级授权白名单 `authorizedArtifactIDs`**：因 `artifact.Registry` 为 Run 级共享，本片为每个任务维护独立的 `authorizedArtifactIDs map[string]struct{}`（含通过 `ListDirectoryFiles` 发现的合法子文件 ID），所有只读投影工具在查表前**先校验 `artifact_id` 在本任务白名单内**，杜绝跨节点越权读取，且**严禁接受裸文件系统路径**；
     - 底层直接复用 `artifact.Registry.ReadPage(id, offsetBytes, maxBytes)`（`os.OpenRoot` 防逃逸 + UTF-8 合法字符边界 + `Truncated`）、`ListDirectoryFiles`（排除符号链接）与 `evidence.SearchArtifact` / `QuoteRegistry.CaptureMatchWithContext`（在 `r42_search_artifact`/`r42_search_artifacts` 中铸造可信 `quote_ref`）：
       - 共享只读查询工具（7 个）：`r42_list_artifacts`、`r42_list_artifact_files`、`r42_read_artifact`、`r42_search_artifact`、`r42_search_artifacts`、`r42_read_artifact_json_schema`、`r42_query_artifact_json`；
       - QC 专属只读展开工具：`r42_qc_expand_quote`（向 `collection_qc` 与 `final_qc` 暴露，沿用 v1 固定窗口 `beforeLines=1, afterLines=1`，校验 `quote_ref` 关联的 `artifact_id` 在 `authorizedArtifactIDs` 内后委托 `evidence.QuoteRegistry.Expand`）；
       - **Final QC 终结工具扩展缝**：`final_qc` 阶段仅在注入 `QCLedgerSubmitter` 回调（由分片 `020` 提供）时注册 `r42_submit_final_qc`；
     - 全部工具经 `019a` 的 `RedactingToolHandler` 包装返回，且在 `registry.go` 默认挂载为 `ProtocolToolProvider`。
- **严禁触碰的禁区**：
  - 严禁导入或修改 `internal/cli`；
  - 严禁在本片实现 Research `r42_write_markdown`/`r42_patch_markdown`、`r42_capture_quote` 或批量机械校验中间件（留给分片 `019c`）；
  - 严禁在 `collection_qc` 或 `final_qc` 中暴露任何写工具或 shell 工具；
  - 严禁在本片实现 `QCLedger` 解析或 `revise_triage`（留给分片 `020`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/nibexec/tools/collection_protocol.go` | Collection 5 协议工具 + `WrapCollectionAcquisitionTools` 闸门与 `r42_collection_qc_verdict` |
| Create | `internal/nibexec/tools/qc_projection.go` | 任务级 `authorizedArtifactIDs` 7 只读投影工具、`r42_qc_expand_quote` 与 `QCLedgerSubmitter` 缝 |
| Create | `internal/nibexec/tools/collection_qc_test.go` | 覆盖 `AcquisitionGate`/`batch=10`、任务级白名单越权拒收、UTF-8 分页与 5 探针对抗测试 |
| Modify | `internal/nibexec/tools/registry.go` | 默认装配 `019b` `ProtocolToolProvider` 与 `WrapCollectionAcquisitionTools` 至 `NewTaskToolRegistry` |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **Collection 与 Collection QC 单测（`internal/nibexec/tools/collection_qc_test.go`）**：
   - 未调 `r42_set_information_needs` 前调用采集工具被 `BeginCollectionToolCall()`/`CollectionToolGate()` 拒绝；达 `batch = 10` 后采集工具被 `AcquisitionGate.Acquire()` 拦截；`r42_save_artifact` 经 `AllowsArtifactPath` + `WriteNew` 独占创建并提示 `next_action: "r42_collection_checkpoint"`；
   - `collection_qc` 同时包含 `r42_read_information_needs` 与 `r42_collection_qc_verdict`，正确读取 `CheckpointOutput.NeedDispositions` 并调用 `ApplyQCAssessments`；
   - `final_qc` 工具列表仅含只读投影工具 + `r42_qc_expand_quote` + `r42_starlark`（+ 可选 `QCLedgerSubmitter`），零写工具、零 shell。
2. **`TestCollectionAndQCProjection_Adversarial`（5 探针）**：
   - Probe 1：Run 级 `artifact.Registry` 中存在兄弟任务的合法 `artifact_id`，但不在当前任务 `authorizedArtifactIDs` 中 → `r42_read_artifact` 与 `r42_qc_expand_quote` 均显式拒绝；传入伪造路径 `"../../etc/passwd"` 亦拒绝；
   - Probe 2：证据目录中放置指向工作区外的符号链接 → `r42_list_artifact_files` 自动排除，`r42_read_artifact` 经 `os.OpenRoot` 拒绝逃逸；
   - Probe 3：读取含多字节 UTF-8 字符的超大 artifact 并限制 `max_bytes` → 返回合法 UTF-8 切片（绝不截断半个 rune）且准确标记 `truncated: true`；
   - Probe 4：`r42_search_artifact` 铸造 `quote_ref` 后由 `r42_qc_expand_quote` 展开（固定 `before=1, after=1`），且结果若意外命中任务 Secret 明文经 `RedactingToolHandler` 替换为 `"[redacted]"`；
   - Probe 5：并发从多个 goroutine 调用 `r42_read_artifact` 与 `r42_search_artifacts` → 无数据竞争且 `goleak` 零泄漏。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/nibexec/...` 全绿且 `goleak` 零泄漏。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`（零 `internal/cli` 或 `sofa/internal` 导入）。
