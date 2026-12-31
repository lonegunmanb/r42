# 分片 004：Stage 0 端到端形式化夹具、`MemHarness` 闭环、`formallock` 适配与容器 TLC 正负控总验收

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle II, III, VI）与 [docs/architecture-contract.md](../architecture-contract.md)（§1–§2）。
> **所属阶段**：Stage 0（工程质量底座与形式化工具链就绪 · 第 4 片，Stage 0 收官总验收）
> **前置依赖**：`001`、`002`、`003`
> **工作量预算**：`C=4 (tools/formallock 适配 nib/tlcrunner 真实 API / 最小 3 态参考 Actor 规约夹具 ticket_spec.go / Tier-1 双端生成+go.work 离线 MemHarness 闭环 / Tier-3 //go:build formal 真实 TLC SmartRunner 缓存跳过与安全/活性双负控), B=2 (tools/specgen + nib/actorrt.MemHarness 边界 + nib/tlcrunner + tools/formallock 边界), L=0 (纯新增测试夹具与轻量 formallock 扩展，零存量业务包改写), S=3 (formallock 漏检拦截 + 正例 0s 缓存跳过与计数断言 + 安全不变量破坏与活性违背双负控), G=2 (真实 TLC 形式化门禁 + 全仓 --full --all-tla 总门禁) => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在正式启动 Stage 1 编写 `r42` 四大业务 Actor（`ConfigActor`、`OperatorActor`、`RunActor`、`EventJournalActor`）之前，补齐 `tools/formallock` 对 `nib/tlcrunner` 真实导出 API 的识别，并用一个极简参考 Actor 规约夹具把 Stage 0 全部基础设施（`001` 边界防火墙 + `002` `hookspurity` + `003` `tools/specgen`/`tla2tools`/`verify-tla.go` + `tools/formallock` + `scripts/check-go-quality.go`）端到端串联打通：
  1. **升级 `tools/formallock` 对齐 `nib/tlcrunner` 真实 API（`tools/formallock/formallock.go` + `formallock_test.go`）**：
     - 扩展 `tlcFunctions` / `isTLCCall`：当文件导入 `tlcrunner`（含 `github.com/lonegunmanb/sofa/nib/tlcrunner`）时，识别 `(*tlcrunner.Runner).Verify`（选择器 `Verify`）为真实 TLC 调用（同时保留既有 `RunTLC`、`VerifyModel`、`ExecuteTLC`、`tlcrunner.Run` 兼容）；
     - 扩展 `lockChecks`：识别 `nib/tlcrunner` 真实的锁校验与智能缓存 API——`Execute`（`SmartRunner.Execute`）、`SelectAffectedModels`、`LoadLock`、`CheckDrift`、`CheckModelDrift`（保留既有名称兼容）；
     - 补齐负向单测：证明直接调 `runner.Verify(...)` 且无锁校验的正向 `//go:build formal` 测试必被 `formallock` 拦截，而经 `SmartRunner.Execute` / `LoadLock` 执行的测试正常通过。
  2. **极简 3 态参考 Actor 规约夹具（`tools/specgen/testdata/refticket/ticket_spec.go`）**：
     - 置于 `testdata/`，不污染生产 `contracts/actors/`，且不触发生产 `deadcode`；
     - 严格遵循 `nib/specgen` 真实指令语法：
       - `//sofa:actor name=Ticket type=TicketActor package=refticket domain_type=TicketDomain`
       - `//tla:bound MaxEpoch = 2`
       - 使用 `github.com/lonegunmanb/sofa/nib/actorspec` 标准原语（零 `sofa/internal` 引用）；
     - 建模 3 态工单 Actor（`IDLE -> CLAIMED -> DONE`），带单调 `Epoch` 围栏与 1 条安全不变量 `Inv_DoneHasPositiveEpoch`；将 `CLAIMED -> DONE` 建模为**由 Reminder 驱动的动作**（`OnClaim` 调用 `s.ScheduleReminder("ticket-complete", ...)`，`OnComplete` 标注 `//sofa:rpc method=Complete ... reminder=ticket-complete`），使 `nib/specgen` 的 `renderSpec()` 自动生成 `WF_vars(OnComplete)` 与 `PROPERTIES Live_ClaimedEventuallyDone`（总状态空间 `< 50` 态，真实 TLC 单次耗时 `< 3s`）。
  3. **Tier-1 默认无容器双端生成与离线 `go.work` `MemHarness` 闭环测试（`tools/specgen/e2e_codegen_test.go`）**：
     - 无 build tag，随默认 `go test ./...` 在 `CGO_ENABLED=0` 下高速执行（远低于 `15s` `slowtest` 预算）：
       - 调用 `tools/specgen.Run` 对 `testdata/refticket/ticket_spec.go` 执行 `--check`、`--go-out <tmpDir>` 与 `--tla-out <tmpDir>`；
       - 断言生成 `domain_iface.gen.go`、`ticket_actor.gen.go`、`Ticket.tla` 与 `Ticket.cfg`，通过 `go/parser` 断言所有生成 `.go` 文件的 import 路径仅指向 `github.com/lonegunmanb/sofa/nib/...` 或 `github.com/dapr/go-sdk/actor`（零 `sofa/internal`）；
       - **离线零污染 `MemHarness` 编译运行闭环**：在 `t.TempDir()` 中写入最小 `go.mod`（`module example.com/reftickettest` / `go 1.27.3`）与 `go.work`（`go 1.27.3` + `use (<repoRoot>, .)`），连同生成的 Go 文件、最小纯域实现与 `nib/actorrt.NewMemHarness()` 测试文件，在 `cmd.Dir = tmpDir`、`CGO_ENABLED=0`、`GOWORK=<tmpDir>/go.work`、`GOPROXY=off`（继承宿主 `GOCACHE`/`GOMODCACHE`）下执行 `go test -count=1 .`，验证 `IDLE -> CLAIMED -> DONE` 状态迁移与 `SimulateDeactivate` 持久化重载全绿。
  4. **Tier-3 真实容器/Java TLC 正例与双负控变异测试（`tools/specgen/formal_acceptance_test.go`，`//go:build formal`）**：
     - **环境与路径初始化**：通过 `tlcrunner.FindRepoRoot()` 获取 `repoRoot`，调用 `tla2tools.Ensure`（目标 `tla2tools.ResolveJarPath(repoRoot)`）确保 jar 存在且通过 `PinnedSHA256` 校验，并用 `tlcrunner.FileSHA256` 计算 `jarSHA`；构造 `tlcrunner.Runner{RepoRoot: repoRoot, MaxHeap: "1536m", Workers: "2"}`；所有生成 `.tla`/`.cfg` 与测试用 `proofs.lock.json` 一律落在 `tmpTLA := t.TempDir()`（`ModelArtifact{Dir: tmpTLA, TLAFile: ..., CFGFile: ..., TLA: ..., CFG: ...}`，绝不写入 `verification/tla/generated/`）。
     - **正例测试 `TestFormal_RefTicketPositive`**：
       - 使用 `tlcrunner.SmartRunner` 包装带原子计数器的 `Verifier`（代理至真实 `*tlcrunner.Runner`），配合 `tlcrunner.LoadLock` / `tlcrunner.UpdateLock` / `tlcrunner.SaveLock` 读写 `filepath.Join(tmpTLA, "proofs.lock.json")`（100% 通过 `tools/formallock` 静态检查）；
       - 断言首次执行真实 TLC 通过（`Verify` 调用计数 `== 1`）并落盘 `proofs.lock.json`，二次执行命中缓存以 `0s` 跳过 TLC（`Verify` 累计调用计数仍 `== 1`）。
     - **安全不变量负控 `TestFormal_RefTicketNegativeControl_SafetyBroken`**：
       - 在 `t.TempDir()` 中对生成的 `Ticket.tla` 注入 1 处安全不变量破坏变异（例如允许 `Epoch = 0` 直接跃迁至 `DONE`），调用真实 `Runner.Verify` 并断言 `err == nil`、`res.ExitCode != 0` 且 `res.Stdout + res.Stderr` 含 `Invariant Inv_DoneHasPositiveEpoch is violated`（`Runner.Verify` 对模型违规返回 `err == nil` + 非零 `ExitCode`，仅对运行器启动故障返回非 nil `err`）。
     - **活性破坏负控 `TestFormal_RefTicketNegativeControl_LivenessViolated`**：
       - 在 `t.TempDir()` 中对生成的 `Ticket.tla` 注入 1 处活性破坏变异（屏蔽 `OnComplete` 动作使 `CLAIMED` 永无法到达 `DONE`），调用真实 `Runner.Verify`（注意 `nib/tlcrunner` 始终传入 `-deadlock` 参数）并断言 `err == nil`、`res.ExitCode != 0` 且 `res.Stdout + res.Stderr` 含 `Temporal properties were violated`。
- **严禁触碰的禁区**：
  - 严禁在 `contracts/actors/` 下提前放置 Stage 1 业务规约或向仓库 `verification/tla/generated/proofs.lock.json` 写入临时夹具锁条目；
  - 严禁在 `TestFormal_*` 中使用 `t.Skip()` 静默绕过缺失的容器/Java 环境；
  - 严禁修改任何存量 v1 业务包或 `scripts/deadcode-allowlist.txt`。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `tools/formallock/formallock.go` | 扩展识别 `nib/tlcrunner` 真实调用（`Verify`）与锁校验 API（`Execute` / `SelectAffectedModels` / `LoadLock` / `CheckDrift` / `CheckModelDrift`），保留既有名称兼容 |
| Modify | `tools/formallock/formallock_test.go` | 新增负向与正向单测，验证直接调 `runner.Verify` 无锁校验必被拦截、经 `SmartRunner.Execute` / `LoadLock` 正常放行 |
| Create | `tools/specgen/testdata/refticket/ticket_spec.go` | 极简 3 态参考 Actor 规约夹具（`//sofa:actor` + reminder 驱动 `OnComplete` 生成 `WF_vars`，含 `Inv_DoneHasPositiveEpoch` 与 `Live_ClaimedEventuallyDone`） |
| Create | `tools/specgen/e2e_codegen_test.go` | Tier-1 无容器端到端双端代码生成、零 `sofa/internal` 导入校验、离线 `go.work` + `MemHarness` 编译运行闭环与 `TestStage0Codegen_Adversarial` 五探针测试 |
| Create | `tools/specgen/formal_acceptance_test.go` | `//go:build formal` 真实 TLC 正例（`SmartRunner` + `LoadLock`/`UpdateLock`/`SaveLock` 首次验证与二次 0s 缓存命中）与安全/活性双负控变异测试 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 Tier-1 默认测试（`tools/formallock` & `tools/specgen/e2e_codegen_test.go`）
1. `TestFormallock_DetectsUncachedNibRunnerVerify`：验证 `//go:build formal` 正向测试直接调用 `tlcrunner.Runner.Verify` 而不经过 `SmartRunner.Execute`/`LoadLock` 时触发 violation；使用 `SmartRunner.Execute` 时 0 violation。
2. `TestStage0_RefTicketDualCodegen`：对 `testdata/refticket/ticket_spec.go` 跑通 `--check` + `--go-out` + `--tla-out`，断言 4 个产物全部生成、Go 产物经 `go/format` 无格式偏差且导入路径 100% 落在 `nib/...` / `dapr/go-sdk/actor`。
3. `TestStage0Codegen_Adversarial`（映射 5 探针）：
   - **Probe 1（重入与并行安全）**：并发多次向独立 `t.TempDir()` 执行 `--go-out`/`--tla-out`，断言输出字节逐位确定一致（无 map 遍历乱序漂移）。
   - **Probe 2（换行符指纹一致性）**：验证生成的 `.tla` 与 `.cfg` 在 CRLF/LF 归一化后指纹完全一致。
   - **Probe 3（独立 AST 校验）**：使用 `go/parser` 解析生成的 `domain_iface.gen.go` 与 `ticket_actor.gen.go`，独立断言 `imports` 零命中 `sofa/internal`、`sofa/cmd`、`sofa/tools`、`sofa/pkg`。
   - **Probe 4（错误回滚与非法规约拒止）**：向临时规约副本注入 `[SPEC001]`–`[SPEC008]` 违规，断言 `--check` 返回退出码 `1` 且不生成任何残留输出文件。
   - **Probe 5（离线 `go.work` 真实编译与 `MemHarness` 端到端接线）**：在 `t.TempDir()` 写 `go.mod` + `go.work`（`use (<repoRoot>, .)`），在 `CGO_ENABLED=0`、`GOWORK=<tmpDir>/go.work`、`GOPROXY=off` 下运行 `go test -count=1 .`，验证 `IDLE -> CLAIMED -> DONE` 与 `SimulateDeactivate` 持久化重载全绿。

### 3.2 Tier-3 形式化测试（`tools/specgen/formal_acceptance_test.go`，`//go:build formal`）
1. `TestFormal_RefTicketPositive`：调用 `tla2tools.Ensure` 校验 jar，经 `SmartRunner` + `LoadLock`/`UpdateLock`/`SaveLock` 读写 `filepath.Join(tmpTLA, "proofs.lock.json")`，断言首次真实 TLC 通过（计数器 `== 1`），二次命中缓存 0s 跳过（计数器仍 `== 1`）。
2. `TestFormal_RefTicketNegativeControl_SafetyBroken`：变异 `.tla` 破坏 `Inv_DoneHasPositiveEpoch`，断言真实 `Runner.Verify` 失败且输出含 `Invariant Inv_DoneHasPositiveEpoch is violated`。
3. `TestFormal_RefTicketNegativeControl_LivenessViolated`：变异 `.tla` 阻断 `OnComplete`，断言真实 `Runner.Verify` 失败且输出含 `Temporal properties were violated`。

---

## 4. 验收门禁

1. `go test -race -count=1 ./tools/formallock/... ./tools/specgen/...` 全绿且单测耗时 `< 15s`。
2. `go test -tags=formal -count=1 -v ./tools/specgen/...` 真实 TLC 正例（含二次缓存跳过）与双负控变异测试全绿。
3. `go run ./scripts/check-go-quality.go --full --all-tla -enforce-pending-impl` 全 5 阶段绿灯退出码 `0`（含 `tests/arch`、`hookspurity`、`formallock`、`deadcode`、`slowtest` 与 `verify-tla.go`），标志着 **Stage 0 全面收官，正式具备进入 Stage 1 TLA+ 业务 Actor 建模条件**。
