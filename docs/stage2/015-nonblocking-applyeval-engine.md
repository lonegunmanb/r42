# 分片 015：`internal/applyeval` 毫秒级非阻塞延迟 HCL 求值引擎

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、II、V）与 [docs/architecture-contract.md](../architecture-contract.md)（§2.1、§3）。
> **所属阶段**：Stage 2（HCL v2、插件锁文件、自包含 `.r42plan` 与非阻塞求值 · 第 7 片）
> **前置依赖**：分片 `011c`、`012`、`014`
> **工作量预算**：`C=3 (纯计算函数集与 BuildEvalContext+拓扑 locals 环检测 / EvalReadyResearch 与 EvalDynamicResearch 五步求值管线 / EvalReadyS3Folder 与 EvalOutputs 求值), B=2 (internal/plan + internal/module/spec + internal/s3/spec 快照解码边界 + hcl/v2 与 hclfuncs 纯函数边界), L=0 (纯新增包 internal/applyeval，零存量业务包改写), S=3 (未就绪上游返回 ErrUnresolvedUpstream 与未就绪 local 保持 DynamicVal / LocalExpressions 静态图环检测 / 敏感标记端到端传播与禁用磁盘及壁钟函数), G=0 (纯 Go 单元测试与 Benchmark) => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在新建的纯内存计算包 **`internal/applyeval/`** 中实现供 `RunActor` 单回合内直接调用的毫秒级非阻塞延迟 HCL 求值引擎（零磁盘 I/O、零网络 I/O、零壁钟依赖、零外部子进程），100% 兼容存量 v1 HCL 属性契约，支持延迟静态 `research`、有序动态 `tasks` 物化、`s3_folder` 绑定与根 `output` 求值：
  1. **零 I/O 纯函数表（`internal/applyeval/functions.go`）**：
     - 显式构建 `PureFunctions(logicalRunWD string) map[string]function.Function`：
       1. 从 `github.com/lonegunmanb/hclfuncs.Functions("")` 仅挑选纯计算函数，**显式剔除全部宿主磁盘/环境 I/O 函数**（`file`、`fileexists`、`fileset`、`filebase64`、`filemd5`、`filesha1`/`filesha256`/`filesha512`、`templatefile`、`abspath`、`pathexpand`、`timestamp` 等）；
       2. 从 `internal/config.Functions()` 仅保留纯函数 `one`、`tool_name`、`jsondecodewithtype`，**显式剔除**依赖宿主机进程/壁钟的 `cwd`（`os.Getwd()`）与 `local_timestamp`（`time.Now()`）；
       3. 注册 `researchspec.ArtifactReferenceFunction(nil)` 为 `"artifact"`，并对 `run_wd`/`block_wd` 提供确定性逻辑路径（若未传 `logicalRunWD` 则显式报错拒绝）。
  2. **纯内存运行时求值上下文与静态环检测 `locals`（`internal/applyeval/context.go`）**：
     - 冻结与 v1 HCL 100% 对齐的运行时快照输入类型：
       - `ArtifactRuntimeState{ID string, Name string, RelPath string, BlobRef string, ContentSHA256 string}`
       - `ResearchRuntimeResult{Address string, Name string, Path string, BlobRef string, Result *string, Artifacts map[string]ArtifactRuntimeState}`
       - `DynamicResearchRuntimeResult{Address string, Name string, Tasks []ResearchRuntimeResult}`（严格按索引有序，对应 `<addr>.tasks[0]`, `<addr>.tasks[1]`）
       - `S3FolderRuntimeResult{Address string, Name string, Bucket string, Prefix string, Root string, ObjectCount int}`
       - `VarOverride{Value cty.Value, Sensitive bool}`
       - `RuntimeSnapshot{RunID string, LogicalRunWD string, Research map[string]ResearchRuntimeResult, DynamicResearch map[string]DynamicResearchRuntimeResult, S3Folders map[string]S3FolderRuntimeResult, VarOverrides map[string]VarOverride}`
     - `BuildEvalContext(planned *plan.Plan, snap RuntimeSnapshot) (*hcl.EvalContext, error)`：
       - 载入 `planned.Context()`（已由 `plan.Unmarshal` 保留 `SensitivePaths`）并合并 `snap.VarOverrides`（`Sensitive == true` 挂 `corespec.MarkSensitive`）；
       - 严格按 v1 属性契约注入已完成上游：`research.<kind>.<name>` 暴露 `path`、单数 **`artifact`**（经 `researchspec.ArtifactsValueWithIDs` 构建）与 **`result`**（`*string`）；动态任务经 `researchspec.AppliedDynamicTaskValue` 暴露 `{"tasks": cty.TupleVal(results)}`；`s3_folder.<name>` 暴露 `result.{bucket, prefix, root, object_count}`；
       - **`LocalExpressions` 静态依赖图环检测 + 拓扑求值**：先用 `hcl.Expression.Variables()` 提取 `local.*` 依赖边并执行 Kahn/DFS 环检测（检测到环立即返回错误）；再按拓扑序求值——若某 `local` 引用了尚未完成的上游 `research.*`（`!value.IsWhollyKnown()`），**保持为 `cty.DynamicVal` 而不误报为环依赖**。
  3. **静态/延迟静态/动态 `research` 五步求值管线（`internal/applyeval/research.go`）**：
     - 严格遵循真实签名 `ResearchPlan.Resolve(config researchspec.Config)` 与 `DynamicResearchPlan.Resolve(config researchspec.Config)`（二者接收已解码 `researchspec.Config`，而非 `*hcl.EvalContext`）：
       - `EvalReadyResearch(evalCtx *hcl.EvalContext, node plan.NodeSpec, tools map[string]plan.ToolSpec) (modulespec.ResearchPlan, error)`：先 `modulespec.DecodeResearchPlan(node.Config)`；若 `Expression == ""` 直接返回；否则执行五步管线：(1) `hclsyntax.ParseExpression` + `expr.Value(evalCtx)`；(2) 若 `!value.IsWhollyKnown()` 返回哨兵错误 `ErrUnresolvedUpstream`；(3) `researchspec.DecodeDynamicTask(value)`；(4) `researchspec.ResolveArtifactReferences(cfg)`；(5) `planned.Resolve(cfg)` + `modulespec.ValidateResearchToolIDs(cfg, tools)`；
       - `EvalDynamicResearch(evalCtx *hcl.EvalContext, node plan.NodeSpec, tools map[string]plan.ToolSpec) (MaterializedDynamicResearch, error)`：先 `modulespec.DecodeDynamicResearchPlan(node.Config)`；对 `Expression` 执行五步管线（第 3 步调用 `researchspec.DecodeDynamicTasks(value)` 校验 `list`/`tuple`），返回有序 `MaterializedDynamicResearch{Serial bool, Tasks []MaterializedResearchTask}`，其中 `MaterializedResearchTask{Index int, Address string, TaskValue cty.Value, Plan modulespec.ResearchPlan}`（`Address = fmt.Sprintf("%s.tasks[%d]", node.Address, idx)`，严格保序）。
  4. **`s3_folder` 绑定与根 `output` 求值（`internal/applyeval/s3_outputs.go`）**：
     - `EvalReadyS3Folder(node plan.NodeSpec, snap RuntimeSnapshot) (MaterializedS3Folder, error)`：调用 `s3spec.DecodeFolderPlan(node.Config)`，基于真实 `FolderConfig` 字段输出 `MaterializedS3Folder{Provider s3spec.ProviderConfig, Bucket string, Source string, Prefix string, Exclude []string, Retry s3spec.RetryOverride, UpstreamBlobRef string}`（按 `UseRunIDSubfolder` + `snap.RunID` 计算最终 `Prefix`，并按 `Source` 匹配 `snap.Research` / `snap.DynamicResearch` 的 `Path` 解析 `UpstreamBlobRef`；若匹配到未完成上游返回 `ErrUnresolvedUpstream`）；
     - `EvalOutputs(evalCtx *hcl.EvalContext, planned *plan.Plan) (map[string]EvaluatedOutput, error)`：冻结 `EvaluatedOutput{Value cty.Value, Description string, Sensitive bool}`，对 `Expression != ""` 的输出重新求值，只要原计划 `output.Value` 已标记敏感或求值结果 `value.ContainsMarked()` 即置 `Sensitive = true` 且**不剥离 `Value` 上的敏感标记**。
- **严禁触碰的禁区**：
  - 严禁在 `internal/applyeval` 中执行任何 `os.ReadFile`/`os.Getwd`/`time.Now`/HTTP/gRPC/子进程调用；
  - `Kind == "module"` 子模块运行期 `var.*` 绑定与递归调度属于 Stage 4 `RunActor` 编排职责，本片显式不做；
  - 严禁引入 `sofa` 专属的 `source`/`merge`/`after` 概念或虚构 `s3_folder` 字段（如 `delete_stale`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/applyeval/functions.go` | `PureFunctions` 纯函数白名单（剔除磁盘/壁钟函数，保留 `artifact` 与纯 `config`/`hclfuncs` 子集） |
| Create | `internal/applyeval/context.go` | `RuntimeSnapshot` 值类型、`BuildEvalContext`（v1 属性注入）与 `LocalExpressions` 静态环检测及拓扑求值 |
| Create | `internal/applyeval/research.go` | `EvalReadyResearch`、`EvalDynamicResearch` 五步管线与 `ErrUnresolvedUpstream` 围栏 |
| Create | `internal/applyeval/s3_outputs.go` | `EvalReadyS3Folder`（基于真实 `s3spec.DecodeFolderPlan`）与 `EvalOutputs`（保留敏感标记） |
| Create | `internal/applyeval/eval_test.go` | 覆盖静态/延迟静态/有序动态 `tasks`/`s3_folder`/`output`、5 探针对抗测试与 `BenchmarkApplyEval` |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **核心求值单测（`internal/applyeval/eval_test.go`）**：
   - 上游 `research.static.a` 完成后，`BuildEvalContext` 暴露 `path`/`artifact`/`result` 并重求值 `local.topic`，`EvalReadyResearch` 经五步管线解出延迟静态节点并校验 `ValidateResearchToolIDs`；
   - `EvalDynamicResearch` 按索引 `0, 1, ..., 10` 严格保序生成 `<addr>.tasks[i]`（验证 `"tasks[10]"` 不早于 `"tasks[2]"`），并将结果以 `{"tasks": cty.TupleVal(...)}` 注入下游上下文；
   - `EvalReadyS3Folder` 按 `s3spec.DecodeFolderPlan` 计算 `UseRunIDSubfolder` `Prefix` 并绑定 `UpstreamBlobRef`；`s3_folder.<name>` 注入 `result.{bucket, prefix, root, object_count}`；
   - `EvalOutputs` 端到端保留嵌套 `cty` 敏感标记。
2. **`TestApplyEval_Adversarial`（5 探针）+ `BenchmarkApplyEval`**：
   - Probe 1：上游未完成时调用 `EvalReadyResearch` / `EvalDynamicResearch` → 精确返回 `ErrUnresolvedUpstream`，且引用该上游的 `local.*` 保持 `cty.DynamicVal` 不误报为环；
   - Probe 2：`LocalExpressions` 含 `local.a -> local.b -> local.a` 环依赖 → 静态图环检测立即报错；
   - Probe 3：表达式尝试调用 `file("/etc/passwd")`、`cwd()` 或 `local_timestamp()` → 均被 `PureFunctions` 拒绝；
   - Probe 4：敏感 `VarOverride` 经 `local` 拼接流向 `output` → `EvaluatedOutput.Sensitive == true` 且 `Value.ContainsMarked() == true`；
   - Probe 5：50 节点 + 20 `local` 在 `TestApplyEval_Adversarial` 下验证 `< 200ms`（`-race` CI 安全上界）且零 goroutine 泄漏（`goleak`），另以 `BenchmarkApplyEval` 量化纯 CPU 毫秒级延迟。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/applyeval/...` 全绿（全部导出符号被测试调用，通过 `deadcode -test`）。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
