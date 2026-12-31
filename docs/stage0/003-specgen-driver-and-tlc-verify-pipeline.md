# 分片 003：`tools/specgen` 薄驱动、`tools/tla2tools` 验签下载与 `scripts/verify-tla.go` 增量验证管线

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle III & VI）与 [docs/architecture-contract.md](../architecture-contract.md)（§1–§2）。
> **所属阶段**：Stage 0（工程质量底座与形式化工具链就绪 · 第 3 片）
> **前置依赖**：`001`、`002`
> **工作量预算**：`C=3 (tools/tla2tools 锁定 SHA-256 验签下载与 fetch-tla2tools.go / tools/specgen 薄驱动封装 nib/specgen+tlcrunner 与只读 --check-lock 分阶段校验 / scripts/verify-tla.go 规约发现与单源委托), B=3 (nib/specgen 边界 + nib/tlcrunner 边界 + scripts/check-go-quality.go Stage 5 接线), L=0 (纯新增工具与脚本，零存量业务包改写), S=2 (SHA-256 篡改拒绝/Windows 并发重命名竞态与缓存命中 + CheckDiskDrift/CheckDrift 与 0s 缓存/显式 --force 分支), G=2 (形式化验证工具链门禁) => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在不重复造轮子（直接复用 `github.com/lonegunmanb/sofa/nib/specgen` 与 `nib/tlcrunner`）的前提下，为 `r42` 补齐“模型先行 → 双端生成（Go + TLA+）→ 漂移校验 → `proofs.lock.json` 增量 TLC 验证”的单一事实源命令行与脚本管线，并无缝接入 `scripts/check-go-quality.go` 第 5 阶段：
  1. **锁定版 `tla2tools.jar` 幂等下载与校验器（`tools/tla2tools/fetch.go` + `scripts/fetch-tla2tools.go`）**：
     - 锁定官方 TLA+ `v1.7.1` 工具包：
       - `PinnedURL = "https://github.com/tlaplus/tlaplus/releases/download/v1.7.1/tla2tools.jar"`
       - `PinnedSHA256 = "d532ba31aafe17afba1130f92410d9257454ff7393d1eb2fe032f0c07f352da5"`
       - `URLEnvVar = "R42_TLA2TOOLS_URL"`（镜像或单测 `httptest` 覆盖，**仍强制校验 `PinnedSHA256`**）
       - `PathEnvVar = "TLA2TOOLS_JAR"`（容器预置只读 jar 路径）
     - **与 `nib/tlcrunner.ResolveJarPath` 100% 对齐的路径解析**：`ResolveJarPath(repoRoot)` 严格遵循 `nib/tlcrunner.ResolveJarPath(repoRoot)` 优先级——先查 `<repoRoot>/tools/tla/tla2tools.jar`（若已存在则采用），仅当仓内 jar 不存在且 `TLA2TOOLS_JAR` 非空时才回退至 `TLA2TOOLS_JAR`（彻底杜绝校验器与 `tlcrunner` 执行不同 jar 的脑裂）。当解析目标来自 `TLA2TOOLS_JAR` 时，`Ensure` 严格以**只读模式**校验其存在性与 `PinnedSHA256`（缺失或摘要不符直接 Fail-Closed 报错，绝不向只读外部路径写入）。
     - **HTTP 安全与 Windows 并发原子落盘**：
       - 若仓内 `jarPath` 已存在且流式 SHA-256 等于 `PinnedSHA256`，零网络请求直接返回；
       - 下载时使用带 `5 * time.Minute` 超时的可注入 `*http.Client`（`http.NewRequestWithContext`，单测结束时 `CloseIdleConnections()` 防 `goleak`），校验 `resp.StatusCode == http.StatusOK`，通过 `io.LimitReader(resp.Body, 64<<20)`（上限 64 MiB）同步写入同目录临时文件 `os.CreateTemp(filepath.Dir(jarPath), ".tla2tools-*.tmp")` 与 SHA-256 摘要器；
       - 核对 `PinnedSHA256` 通过后，**必须先 `tmp.Close()`，再 `os.Chmod(tmpPath, 0o644)`，最后 `os.Rename(tmpPath, jarPath)`**；若 `os.Rename` 在 Windows 并发写竞态下报错，立即复验 `jarPath` 的 SHA-256——若并发胜出者已写入合法文件则删除 `tmpPath` 并返回 `nil`，否则删除 `tmpPath` 并报错（校验失败绝不覆盖既有完好文件）。
     - `scripts/fetch-tla2tools.go`（`//go:build ignore`）：定位 `repoRoot` 调用 `tla2tools.Ensure` 落盘至 `tools/tla/tla2tools.jar`（已列入 `.gitignore`）。
  2. **`tools/specgen` 单一事实源薄驱动（`tools/specgen/runner.go` + `tools/specgen/cmd/specgen/main.go`）**：
     - 直接委托 `github.com/lonegunmanb/sofa/nib/specgen` 的真实导出函数：**`ParseFile`**、**`Validate`**（`[SPEC001]`–`[SPEC008]`）、**`Check`**、**`GenerateGo`**、**`GenerateTLA`**、**`ParseComposeFile`** 与 **`GenerateCompose`**，以及 `github.com/lonegunmanb/sofa/nib/tlcrunner`；
     - 支持完整标志集：`--spec <path>`（可重复，单文件或目录）、`--compose <path>`（可重复）、`--check`（仅校验 `[SPEC001]`–`[SPEC008]`，不写文件）、`--go-out <dir>`、`--tla-out <dir>`、`--verify`、`--update-lock`、`--check-lock`、`--base-ref <ref>`、`--force`；
     - **显式纵深防御 `DefaultModuleImports()`**：调用 `nib/specgen.GenerateGo(ir, opts)` 时显式传入：
       ```go
       ModuleImports: map[string]string{
           "actorrt":  "github.com/lonegunmanb/sofa/nib/actorrt",
           "protocol": "github.com/lonegunmanb/sofa/nib/protocol",
           "turnrt":   "github.com/lonegunmanb/sofa/nib/turnrt",
           "actor":    "github.com/dapr/go-sdk/actor",
       }
       ```
       从入口锁死生成代码的导入路径仅限 `nib/...` 与 `dapr/go-sdk/actor`。
     - **防伪造只读 `--check-lock` 校验时序与可注入 `Verifier`**：
       - 在 `tools/specgen.Options` 中暴露可注入的 `Verifier tlcrunner.Verifier`（默认构造 `tlcrunner.Runner`，未设 `SOFA_TLC_MAX_HEAP` / `SOFA_TLC_WORKERS` 时注入安全默认值 `MaxHeap: "1536m"`、`Workers: "2"`）；
       - 在 `--check-lock` 模式下严格执行 `tlcrunner.CheckDiskDrift` → `tlcrunner.CheckDrift` → **将重生成的 `.tla`/`.cfg` 暂存至 `t.TempDir()` / `os.MkdirTemp` 供 `SmartRunner.Execute` 验证，严禁在 `--check-lock` 模式下写盘修改 `verification/tla/generated/`**。
  3. **极简委托脚本（`scripts/verify-tla.go`，`//go:build ignore`）**：
     - 由 `scripts/check-go-quality.go` 第 5 阶段直接调用（无参数时默认等同 `--verify --check-lock`，支持透传 `--force`、`--update-lock` 与 `--base-ref <ref>`）；
     - 发现 `contracts/actors/` 下全部 `*_spec.go` 与 `*_compose.go`：
       - 若为 `0` 个文件（Stage 0 基线态），打印 `"verify-tla: 0 formal specs under contracts/actors; skipping"` 并以退出码 `0` 正常结束；
       - 若 `≥ 1` 个文件，先调用 `tla2tools.Ensure` 校验 jar，再**直接委托 `tools/specgen.Run(...)`** 执行漂移检查与 `proofs.lock.json` 增量 TLC 校验，**严禁在 `scripts/verify-tla.go` 重复实现第二套漂移/锁校验逻辑**。
  4. **`deadcode` 零白名单约束**：因 `//go:build ignore` 脚本不被 `deadcode -test -json ./...` 视为入口，`tools/tla2tools` 与 `tools/specgen` 中的每个导出函数与方法均须由 `tools/specgen/cmd/specgen/main.go` 或对应 `*_test.go` 直接覆盖，本片**严禁向 `scripts/deadcode-allowlist.txt` 新增任何条目**。
- **严禁触碰的禁区**：
  - 严禁在 `r42` 复制粘贴 `nib/specgen` 的 AST 解析与代码生成源码（必须直接 import `github.com/lonegunmanb/sofa/nib/specgen`）；
  - 严禁在 `cmd/` 下创建 `cmd/specgen`；
  - 严禁在本片编写 Stage 1 真实业务 Actor 规约（`contracts/actors/` 保持为空，夹具端到端容器 TLC 验收由 `004` 独立闭环）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `tools/tla2tools/fetch.go` | 实现 `ResolveJarPath(repoRoot)`、`Ensure`（`R42_TLA2TOOLS_URL` / 只读 `TLA2TOOLS_JAR`、64 MiB 限流、流式 SHA-256、Windows 关句柄后原子重命名与并发胜出复验） |
| Create | `tools/tla2tools/fetch_test.go` | 基于 `httptest.NewServer`（`CloseIdleConnections` 防 `goleak`）覆盖首次下载、缓存命中零请求、摘要篡改拒绝、`TLA2TOOLS_JAR` 只读校验、Windows 并发 `Ensure` 与五探针对抗测试 |
| Create | `scripts/fetch-tla2tools.go` | `//go:build ignore` 跨平台拉取脚本（`tools/tla/tla2tools.jar`） |
| Create | `tools/specgen/runner.go` | 实现 `Options`（含可注入 `tlcrunner.Verifier`）、`Run(args, stdout, stderr)`、`DefaultModuleImports()`，封装 `nib/specgen`（`ParseFile`/`Validate`/`Check`/`GenerateGo`/`GenerateTLA`/`ParseComposeFile`/`GenerateCompose`）+ `nib/tlcrunner`（`CheckDiskDrift`/`CheckDrift`/临时目录只读 `--check-lock`） |
| Create | `tools/specgen/runner_test.go` | 覆盖参数解析、`DefaultModuleImports()` 断言、非法标志/空 spec 退出码、`--check-lock` 只读不写盘断言与注入 stub `Verifier` 的 0s 缓存/`--force` 分支测试 |
| Create | `tools/specgen/cmd/specgen/main.go` | 调用 `specgen.Run(os.Args[1:], os.Stdout, os.Stderr)` 的薄 CLI 入口 |
| Create | `scripts/verify-tla.go` | `//go:build ignore` 跨平台发现脚本（0 规约优雅跳过；有规约时校验 jar 并直接委托 `tools/specgen.Run`，默认 `--verify --check-lock`，支持 `--force`/`--update-lock`/`--base-ref`） |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程与契约测试
1. `TestTLA2Tools_EnsureAndCacheHit`：起本地 `httptest.NewServer`（测试结束关闭并清理空闲连接），断言首次下载落盘成功（`0644`），二次调用命中缓存且独立原子 HTTP 计数器严格为 `0`。
2. `TestSpecgen_DefaultModuleImportsAreNibOnly`：断言 `DefaultModuleImports()` 全部指向 `github.com/lonegunmanb/sofa/nib/...` 或 `github.com/dapr/go-sdk/actor`，绝不含 `sofa/internal`。
3. `TestSpecgen_CLIFlagsAndCheckLockReadOnly`：覆盖 `--check`、`--go-out`、`--tla-out`、`--verify`、`--check-lock`、`--update-lock`、`--base-ref`、`--force` 的参数校验与错误退出码（`2` 用法错误、`1` 校验失败、`0` 通过），并验证 `--check-lock` 经 stub `Verifier` 执行时绝不修改目标 `verification/tla/generated/` 目录。

### 3.2 对抗与边界测试（`TestTLA2Tools_Adversarial` & `TestSpecgen_Adversarial`）
- **Probe 1（Windows 并发 `Ensure` 竞态安全）**：使用显式 `close(start)` 屏障让 4 个 goroutine 并发调用 `Ensure` 写入同一 `jarPath`，断言全部返回 `nil`、最终文件摘要合法且目录内零残留 `.tla2tools-*.tmp` 临时文件。
- **Probe 2（摘要篡改、非 200 状态码与超大响应拒止）**：服务端返回错误字节、HTTP 500 或超限载荷时，`Ensure` 必须清理临时文件、绝不覆盖既有完好 jar 并返回明确错误。
- **Probe 3（独立 HTTP 计数与 stub `Verifier` 计数）**：用独立原子计数器验证缓存命中 HTTP 请求数为 `0`、lock 命中时 stub `Verifier.Verify` 调用数为 `0`（而显式 `--force` 时为 `1`）。
- **Probe 4（`TLA2TOOLS_JAR` 优先级与只读 Fail-Closed）**：在无仓内 jar 时验证 `TLA2TOOLS_JAR` 生效且对只读合法文件通过、对只读损坏/缺失文件直接 Fail-Closed 绝不写盘；当仓内 jar 存在时验证 `ResolveJarPath` 优先采用仓内 jar（与 `nib/tlcrunner.ResolveJarPath` 一致）。
- **Probe 5（真实脚本独立 `go vet` 与 0 规约执行）**：分别执行 `go vet ./scripts/fetch-tla2tools.go`、`go vet ./scripts/verify-tla.go`（两条独立命令，避免两 `package main` 重定义冲突）及 `go run ./scripts/verify-tla.go`（在当前 0 规约仓库下退出码 `0`）。

---

## 4. 验收门禁

1. `go test -race -count=1 ./tools/tla2tools/... ./tools/specgen/...` 全绿且单测远低于 `15s`。
2. 两条独立 `go vet` 命令零报错：
   - `go vet ./scripts/fetch-tla2tools.go`
   - `go vet ./scripts/verify-tla.go`
3. `go run ./scripts/check-go-quality.go --full --all-tla` 全 5 阶段绿灯退出码 `0`（Stage 5 `[5/5] tla` 正常执行并报告 `0 formal specs` 跳过，`deadcode` 零新增白名单）。
