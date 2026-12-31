# 分片 001：Go 1.27 对齐、`sofa/nib` 依赖接入、`internal/brand` 与边界防火墙

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)、[docs/architecture-contract.md](../architecture-contract.md)（§1）与 [docs/hcl-contract.md](../hcl-contract.md)。
> **所属阶段**：Stage 0（工程质量底座与形式化工具链就绪 · 第 1 片）
> **前置依赖**：无
> **工作量预算**：`C=3 (Go 1.27.3 & sofa/nib 模块与 CI 对齐 / internal/brand DefaultR42 契约 / .golangci.yml depguard 与 tests/arch 静态边界守卫), B=2 (github.com/lonegunmanb/sofa/nib/brand 边界 + .github/workflows/ci.yml 与 golangci-lint 边界), L=0 (纯配置与新增文件，零存量业务包改写), S=2 (越界导入与非零前缀负向反例 + 跨平台包扫描防自盲校验), G=2 (涉及 go.mod/go.sum 与 CI workflow 全仓门禁) => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：为 `r42` v2.0.0 打通 `github.com/lonegunmanb/sofa/nib/...` 的 Go Module 依赖与编译工具链，固化 `r42` 专属 `brand.Config`，并在合入第一行分布式代码前立起不可绕过的**依赖防火墙**与**单二进制 `cmd/r42` 守卫**：
  1. **Go 1.27.3 工具链、CI 拓扑与 `sofa/nib` 依赖接入（`go.mod`、`go.sum`、`.github/workflows/ci.yml`）**：
     - 将 `go.mod` 的 `go` 指令升级至 `1.27.3`（与 `sofa/go.mod` 及 `erya/go.mod` 对齐），通过 `go get github.com/lonegunmanb/sofa@ece035bb9dbd`（或 `sofa` 最新已推送 `origin/main` 伪版本，**严禁在 `go.mod` 写入本地相对路径 `replace`**）引入 `github.com/lonegunmanb/sofa`，并在干净代理环境 `GOPROXY=https://proxy.golang.org,direct` 下完成 `go mod tidy && go mod verify`。
     - **上游 `sofa/go.mod` 非可移植 `replace` 风险前置校验（CRITICAL）**：`sofa/go.mod` 当前含 `require github.com/lonegunmanb/nib/sdk/go v0.0.0` 与 `replace github.com/lonegunmanb/nib/sdk/go => ./nib/sdk/go`（Go 仅在主模块生效 `replace`）。若本片在干净 `GOPROXY` 下执行 `go mod tidy` / `go mod verify` 因 `nib/sdk/go v0.0.0` 报错，须立即暂停并先在上游 `sofa` 发布/修复 `nib/sdk/go` 版本（即使本片因 Go 1.17+ 惰性图裁剪而仅引 stdlib-only 的 `nib/brand` 通过，也须登记为 Stage 3 引入 `nib/harness` 前的硬前置项）。
     - **`.github/workflows/ci.yml` 精确无重复拓扑**：
       - 将 `test`、`checkpoint-windows`、`lint`、`actionlint` 四个 job 的 `go-version` 全部升级至 `"1.27.3"`；
       - 在 `lint` job 中保留 `golangci/golangci-lint-action@v9` 并将 `with.version` 升级至 `v2.16.0`（注意 `v2.16.0` 是 `with.version` 输入而非 action tag）；
       - 在 `test` job 中通过官方发布包/缓存方式预装 `golangci-lint v2.16.0` 到 `PATH`（避免 `ensureCachedGolangCILint` 每次从源码编译 `golangci-lint`，且不使用 `golangci-lint-action` 不存在的 `install-only` 参数），再执行 **`go run ./scripts/check-go-quality.go --full --no-race`** 替代重复的 `Vet` 与非 race `Test` 步骤（同步覆盖 `gofmt`、`go vet`、`golangci-lint`、`slowtest`、`deadcode`、`formallock`），并**保留独立的 `go test ./... -race -shuffle=on -count=1` 步骤**以确保 `-shuffle=on` 不退化；
       - 若 `sofa` 引入导致 `github.com/lonegunmanb/golden` 经 MVS 升级并引起存量 `golden` 消费包（`internal/config`、`internal/module`、`internal/plan` 等）编译或行为变化，必须立即上报升级决策，严禁在本片静默绕过或顺手大改存量业务包。
  2. **定义 `r42` 产品前缀配置（新建 `internal/brand/brand.go` 与 `internal/brand/brand_test.go`）**：
     - 提供 `DefaultR42() nibbrand.Config`（复用 `github.com/lonegunmanb/sofa/nib/brand`），精确锁定 7 个非空前缀字段：
       - `AppName: "r42"`
       - `PubSubName: "r42-pubsub"`
       - `EventTopicPrefix: "r42"`
       - `EnvVarPrefix: "R42_VAR_"`
       - `PlanExtension: ".r42plan"`
       - `ToolPrefix: "r42_"`
       - `ContainerRootDir: "/.r42"`
     - 确保 `DefaultR42().WithDefaults()` 返回与 `DefaultR42()` 逐字段全等（无任何字段回退到 `nib` 或 `sofa` 默认值），且 `DefaultR42().WorkerEventsTopic() == "r42.worker.events"`。
  3. **静态依赖防火墙与单二进制守卫（`.golangci.yml` + 新建 `tests/arch/boundary_test.go`）**：
     - 在 `.golangci.yml` 启用 `depguard`（**纯 `deny` 规则，严禁写 `allow` 列表以免 `list-mode: original` 误杀 stdlib 与第三方包，且不对 `_test.go` 豁免**），并刷新旧 `v2.12.2 / Go 1.26` 注释为“v1.0.0 存量基线豁免说明”：
       ```yaml
       linters:
         enable:
           # ... existing linters ...
           - depguard
         settings:
           depguard:
             rules:
               no_cgo:
                 deny:
                   - pkg: C
                     desc: "CGo is forbidden in r42; keep all production and test Go code pure Go"
               no_sofa_non_nib:
                 deny:
                   - pkg: github.com/lonegunmanb/sofa/internal
                     desc: "r42 must not import sofa/internal; import github.com/lonegunmanb/sofa/nib/... only"
                   - pkg: github.com/lonegunmanb/sofa/cmd
                     desc: "r42 must not import sofa/cmd; import github.com/lonegunmanb/sofa/nib/... only"
                   - pkg: github.com/lonegunmanb/sofa/tools
                     desc: "r42 must not import sofa/tools; import github.com/lonegunmanb/sofa/nib/... only"
                   - pkg: github.com/lonegunmanb/sofa/pkg
                     desc: "r42 must not import sofa/pkg; import github.com/lonegunmanb/sofa/nib/... only"
       ```
     - 在 `tests/arch/boundary_test.go` 编写不依赖外部二进制的纯 Go 架构测试（**必须向上定位 `go.mod` 获取 `repoRoot`，将 `cmd.Dir = repoRoot`**，且通过 `cmd.Env = qualityscope.PureGoEnv(os.Environ())` 注入 `CGO_ENABLED=0` 而非 `t.Setenv`，保证 100% 兼容 `t.Parallel()`）：
       - `TestArch_NoForbiddenSofaOrCGoImports`：对默认构建与 `-tags=integration` 执行 `go list -json ./...`，先断言返回包列表非空且包含已知锚点包 `github.com/lonegunmanb/r42/cmd/r42` 与 `github.com/lonegunmanb/r42/internal/brand`（防自盲扫描），再断言全仓所有包的 `Imports` / `TestImports` / `XTestImports` 零命中 `sofa/{internal,cmd,tools,pkg}` 且零命中 `"C"`；
       - `TestArch_SingleCmdBinary`：调用 `os.ReadDir(filepath.Join(repoRoot, "cmd"))`，断言 `len(entries) == 1 && entries[0].IsDir() && entries[0].Name() == "r42"`（同时拦截额外子目录与散落于 `cmd/` 根目录的 `.go` 文件）。
     - `deadcode` 可达性由 `scripts/check-go-quality.go` 统一执行（`deadcode -test -json ./...`）：`internal/brand.DefaultR42` 已由 `internal/brand/brand_test.go` 覆盖可达，**本片无需修改 `scripts/deadcode-allowlist.txt`**（避免触发双向失效白名单报错）。
- **严禁触碰的禁区**：
  - 严禁在 `go.mod` 中使用本地路径 `replace => ../sofa`；
  - 严禁修改任何 `cmd/r42` 业务逻辑、`internal/research`、`internal/coordinator`、`internal/cli` 或存量 `docs/examples/*`；
  - 严禁在本片创建 `tools/hookspurity`、`tools/specgen` 或任何 `contracts/actors/*_spec.go`（分属 `002`、`003` 与 Stage 1）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `go.mod`、`go.sum` | 升级 `go 1.27.3`；引入 `github.com/lonegunmanb/sofa`（固定已推送提交伪版本）并 `go mod tidy` |
| Modify | `.github/workflows/ci.yml` | 升级 `go-version: "1.27.3"` 与 `golangci-lint` `with.version: v2.16.0`；在 `test` job 预装 `golangci-lint v2.16.0` 后以 `go run ./scripts/check-go-quality.go --full --no-race` 替代重复 `Vet`/`Test`，并保留 `go test ./... -race -shuffle=on -count=1` |
| Modify | `.golangci.yml` | 在 `linters.enable` 启用 `depguard`，在 `linters.settings.depguard.rules` 写入 `no_cgo` 与 `no_sofa_non_nib` 纯 `deny` 规则；更新 v1.0.0 存量豁免注释 |
| Create | `internal/brand/brand.go` | 实现 `DefaultR42() nibbrand.Config` |
| Create | `internal/brand/brand_test.go` | 验证 7 字段精确值、`WithDefaults()` 幂等性、`WorkerEventsTopic()` 与零 `sofa`/`nib` 残留 |
| Create | `tests/arch/boundary_test.go` | 定位 `repoRoot` 静态验证全仓零 `sofa/{internal,cmd,tools,pkg}` 与 `"C"` 导入、顶层 `cmd/` 唯一目录 `r42`，并含 `TestBoundary_Adversarial` 五探针测试 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程与契约测试
1. `TestDefaultR42BrandContract`：断言 `DefaultR42()` 7 字段值精确匹配 `r42` 契约、`WithDefaults()` 零变更、不含 `sofa` 或 `nib` 字面量。
2. `TestArch_NoForbiddenSofaOrCGoImports`：在 `cmd.Dir = repoRoot` + `qualityscope.PureGoEnv(os.Environ())` 下调用 `go list -json ./...`（覆盖默认构建与 `-tags=integration`），先断言包含 `cmd/r42` 与 `internal/brand`，再断言零包导入 `C` 或 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}`。
3. `TestArch_SingleCmdBinary`：读取 `filepath.Join(repoRoot, "cmd")`，断言 `len(entries) == 1 && entries[0].IsDir() && entries[0].Name() == "r42"`。

### 3.2 对抗与负向测试（`TestBoundary_Adversarial`）
- **Probe 1（兄弟路径与嵌套测试包）**：验证纯函数校验器同时覆盖 `Imports`、`TestImports` 与 `XTestImports`（外部 `_test` 包越界导入同样被拦截）。
- **Probe 2（路径前缀碰撞）**：构造模拟导入表，验证 `github.com/lonegunmanb/sofa/nib/internal/jsoncodec`（合法 `nib/` 子树）**不被误杀**，而 `github.com/lonegunmanb/sofa/internal/actor/run`、`.../sofa/cmd/sofa`、`.../sofa/pkg/foo`、`.../sofa/tools/foo` 均被精准拒绝。
- **Probe 3（独立判官）**：向临时目录注入额外 `cmd/extra-tool` 子目录与散落文件 `cmd/stray.go`，验证单二进制守卫均能真实 fail（非自盲断言）。
- **Probe 4（容错与空输入）**：验证空包列表返回确定性校验失败（拒绝空扫描假绿）。
- **Probe 5（真实边界）**：直接执行真实仓库根目录的 `go list -json ./...` 与 `os.ReadDir(filepath.Join(repoRoot, "cmd"))`，且 CI 通过 `actionlint` 校验 `.github/workflows/ci.yml`。

---

## 4. 验收门禁

1. 干净代理 `GOPROXY=https://proxy.golang.org,direct` 下 `go mod tidy && go mod verify` 通过，且 `go.mod` 不含本地 `replace` 指令。
2. `go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.7` 对 `.github/workflows/ci.yml` 零报错。
3. `go run ./scripts/check-go-quality.go --full` 全 5 阶段绿灯退出码 `0`。
