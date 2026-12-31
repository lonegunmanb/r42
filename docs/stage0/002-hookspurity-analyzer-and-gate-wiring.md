# 分片 002：`tools/hookspurity` 纯域静态分析器（`HP001`–`HP005`）与 Gatekeeper 接线

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle III & VI）与 [docs/architecture-contract.md](../architecture-contract.md)（§2）。
> **所属阶段**：Stage 0（工程质量底座与形式化工具链就绪 · 第 2 片）
> **前置依赖**：`001`
> **工作量预算**：`C=3 (HP001-HP005 go/analysis 规则实现 / 目标包与 gen/*/logic.go 精准匹配含 nib 运行时禁导 / singlechecker 入口与 scripts/check-go-quality.go 自动激活验证), B=2 (golang.org/x/tools/go/analysis & analysistest 边界 + scripts/check-go-quality.go overlap 调度边界), L=0 (纯新增 tools/hookspurity，零存量业务包改写), S=4 (5 条纯度规则正反例 + testdata 夹具 + 非目标包豁免 + _test.go 与生成文件过滤), G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在进入 Stage 1 编写任何 Actor 或四阶段状态机纯域代码之前，落地 `r42` 专属的 `go/analysis` 领域纯度静态检查器 `tools/hookspurity`（置于 `tools/`，绝不进入 `cmd/`），并完成与 `scripts/check-go-quality.go` 的零配置自动接线：
  1. **精确的目标范围匹配（避免误伤 v1 存量 `internal/workflow` 与生成文件）**：
     - 守护以下两类目标（跳过 `*_test.go`、`_test` 外部测试包及 `go test` 生成的 `_testmain.go`）：
       - **纯域包（全文件扫描）**：导入路径匹配 `.../internal/actor/.../domain`（如 `internal/actor/{run,operator,config,journal}/domain`）、`.../internal/phasegate/domain` 或 `.../internal/domain`（及其子包）。
       - **生成 Actor/状态机的手写桥接适配器（仅扫描 `logic.go`）**：导入路径匹配 `.../internal/actor/gen/<name>` 或 `.../internal/phasegate/gen` 时，仅收集非生成的 `logic.go`（跳过 `*_actor.gen.go`、`*_machine.gen.go` 与带 `// Code generated ... DO NOT EDIT.` 头的文件）作为 `targetSet` 执行 `HP001`–`HP005`；所有基于 `pass.Pkg.Scope()` 的诊断（尤其 `HP005`）**必须以 `targetSet` 过滤声明位置**，严禁误报同包生成文件中的结构体或方法。
     - **显式豁免存量 v1 包**：`internal/workflow`（v1.0.0 含 `sync.RWMutex`）及 `internal/cli`、`internal/research` 等非纯域包不纳入扫描，确保 Stage 0 零回归。
  2. **五条硬性纯度规则（`HP001`–`HP005`，全部经 `go/analysis` 报告精确位置与修复建议）**：
     - **`HP001`（并发原语禁令）**：禁止 `go` 语句（`*ast.GoStmt`）、`chan` 类型/`make(chan ...)`、`select` 语句（`*ast.SelectStmt`）、通道发送（`*ast.SendStmt`）与通道接收（`*ast.UnaryExpr` 且 `Op == token.ARROW`），以及导入 `sync`、`sync/atomic`、`golang.org/x/sync`（及其子包）。
     - **`HP002`（外部 I/O 与运行时 SDK 禁令）**：禁止导入 `context`、`os`、`os/*`、`syscall`、`unsafe`、`reflect`、`net`、`net/*`（白名单豁免纯解析包 `net/url`、`net/netip`）、`io/fs`、`io/ioutil`、`path/filepath`、`database/sql`、`database/*`、`plugin`、`runtime`、`runtime/*`、`hash/maphash`、`log`（白名单豁免 `log/slog`）、`github.com/dapr/*`，以及以下 `nib` 运行时/传输子树（**统一采用路径段边界匹配** `strings.HasSuffix(p, "/nib/"+tree) || strings.Contains(p, "/nib/"+tree+"/")`，确保同时拦截包本体与所有子包）：`actorrt`、`daprhost`、`actor/relay`、`client`、`blob`、`turnrt`、`sandbox`、`harness`。放行纯值类型包（如 `nib/model`、`nib/protocol`、`nib/brand`）。
     - **`HP003`（包级可变全局变量禁令）**：禁止一切包级 `var` 声明（包括 map/slice/struct/指针/基础类型变量及 `regexp.MustCompile` 等有状态或副作用初始化），**仅白名单豁免单值纯字面量哨兵错误** `var ErrX = errors.New("<string-literal>")` 或 `var errX = errors.New("<string-literal>")`（严格要求 `len(spec.Names) == 1 && len(spec.Values) == 1`，调用目标为标准库 `errors.New` 且唯一实参为 `token.STRING` 字面量；不豁免 `fmt.Errorf`）。对所有白名单豁免的哨兵 `*types.Var`，扫描 `targetSet` 内全部 AST：若出现在 `AssignStmt` LHS、`RangeStmt`（`Tok == token.ASSIGN`）LHS 或取地址表达式 `&ErrX`（`*ast.UnaryExpr` 且 `Op == token.AND`），立即报告 `HP003`。
     - **`HP004`（非确定性调用禁令）**：禁止调用包级函数（**必须验证 `sig.Recv() == nil`**，避免误报 `time.Time.After(u)` 等纯值方法）：`time.Now`、`time.Since`、`time.Until`、`time.Sleep`、`time.After`、`time.Tick`、`time.AfterFunc`、`time.NewTimer`、`time.NewTicker`，以及 `math/rand`、`math/rand/v2`、`crypto/rand` 中的任意包级函数；同时检查 `crypto/rand.Reader` 作为接收者的方法调用（如 `crypto/rand.Reader.Read(...)`）。允许纯 `time.Time` / `time.Duration` 数值运算、解析与 `t1.After(t2)` 比较。
     - **`HP005`（服务结构体可变接收者状态禁令）**：采用单一确定的 `go/types` 指针接收者判定规则（不使用 `State`/`Domain` 名字猜测）：目标包（且结构体定义位于 `targetSet` 文件内）中**任何声明了至少一个指针接收者方法（`func (s *T) ...`）的结构体 `T`** 均视为服务/逻辑结构体（纯状态数据结构体须使用值接收者或自由函数）。对服务结构体 `T` 执行两项检查：(a) 所有字段类型仅允许基础标量（`bool`/整型/浮点/复数/`string`）、`*slog.Logger`，或递归仅含上述纯类型的定长数组 `[N]E` 与嵌套值结构体（严禁 map/slice/chan/func/interface/任意其他指针）；(b) 方法体内严禁对接收者字段执行写操作或取地址（拦截 `AssignStmt` LHS、`IncDecStmt`、`RangeStmt` `token.ASSIGN` 与 `&s.field` `UnaryExpr{Op: token.AND}`）。
  3. **独立 CLI 入口与 Gatekeeper 自动接线**：
     - 新建 `tools/hookspurity/cmd/hookspurity/main.go`，调用 `singlechecker.Main(hookspurity.Analyzer)`。
     - `scripts/check-go-quality.go` 已内置 `hookspurityMainPath = "tools/hookspurity/cmd/hookspurity/main.go"`；本片落盘后 `go run ./scripts/check-go-quality.go` 自动在 Stage 4 `overlap` 中并发执行 `go run ./tools/hookspurity/cmd/hookspurity ./...`。
     - `deadcode -test -json ./...` 天然将 `package main` 的 `main()` 视为可达根；`tools/hookspurity/analyzer_test.go` 中全部 `Test*` 与 `t.Run` 子测试均须调用 `t.Parallel()` 以满足 `.golangci.yml` 的 `paralleltest` 检查。
- **严禁触碰的禁区**：
  - 严禁在顶层 `cmd/` 下创建 `cmd/hookspurity`（违反单二进制 `cmd/r42` 原则）；
  - 严禁修改 `internal/workflow` 或任何存量 v1 业务代码；
  - 严禁在本片创建 `tools/specgen` 或 `scripts/verify-tla.go`（留给 `003`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `tools/hookspurity/analyzer.go` | 实现 `Analyzer`、`ClassifyImportViolation` 及 `HP001`–`HP005` 全部 AST/types 检查与目标包/`gen/*/logic.go` `targetSet` 过滤 |
| Create | `tools/hookspurity/analyzer_test.go` | 基于 `analysistest.Run` 的正反例测试 + `TestHookspurity_Adversarial` 五探针测试（全部 `t.Parallel()` 合规） |
| Create | `tools/hookspurity/cmd/hookspurity/main.go` | `singlechecker.Main(hookspurity.Analyzer)` CLI 入口 |
| Create | `tools/hookspurity/testdata/src/github.com/lonegunmanb/sofa/nib/actorrt/stub.go` | `analysistest` 最小 1 行类型桩包（供 `bad.go` 验证 `HP002`） |
| Create | `tools/hookspurity/testdata/src/github.com/lonegunmanb/sofa/nib/client/stub.go` | `analysistest` 最小 1 行类型桩包 |
| Create | `tools/hookspurity/testdata/src/github.com/lonegunmanb/sofa/nib/turnrt/stub.go` | `analysistest` 最小 1 行类型桩包 |
| Create | `tools/hookspurity/testdata/src/github.com/lonegunmanb/sofa/nib/model/stub.go` | `analysistest` 最小 1 行类型桩包（供 `valid.go` 验证纯值包放行） |
| Create | `tools/hookspurity/testdata/src/r42/internal/actor/sample/domain/bad.go` | 覆盖 `HP001`–`HP005`（含通道发送/接收、别名 `time.Now`、`crypto/rand.Reader`、`regexp.MustCompile`、哨兵重赋值、指针接收者字段写入）与 `// want` 诊断夹具 |
| Create | `tools/hookspurity/testdata/src/r42/internal/actor/gen/sample/logic.go` | 验证 `gen/<name>/logic.go` 受 `HP001`–`HP005` 门禁守护 |
| Create | `tools/hookspurity/testdata/src/r42/internal/actor/gen/sample/sample_actor.gen.go` | 带 `// Code generated ... DO NOT EDIT.` 头的生成文件夹具，验证其内部指针接收者结构体不被 `HP005` 误报 |
| Create | `tools/hookspurity/testdata/src/r42/internal/phasegate/domain/valid.go` | 验证纯确定性域代码（含 `t1.After(t2)`、`time.Duration`、`net/url`、`log/slog`、`nib/model`、`var ErrX = errors.New("...")`、值接收者纯数据结构体）零误报 |
| Create | `tools/hookspurity/testdata/src/r42/internal/phasegate/domain/valid_test.go` | 含 `sync.Mutex` 与 `time.Now()` 的 `_test.go` 夹具，验证测试文件被正确豁免 |
| Create | `tools/hookspurity/testdata/src/r42/internal/other/skip.go` | 验证非目标包使用 `sync`/`os`/`time.Now()` 零误报 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程与 `analysistest` 夹具测试
1. `TestHookspurity_AnalyzerFixtures`：通过 `analysistest.Run(t, testdata, hookspurity.Analyzer, ...)` 验证：
   - `r42/internal/actor/sample/domain` 精准检出 `HP001`（含 `SendStmt`/`<-ch`）、`HP002`（含 `nib/actorrt`/`nib/client`/`nib/turnrt`）、`HP003`（含 `regexp.MustCompile` 与哨兵重赋值）、`HP004`（含 `time.Tick`/`time.AfterFunc`/`crypto/rand.Reader`）、`HP005`；
   - `r42/internal/actor/gen/sample` 中 `logic.go` 检出违规，而同包 `sample_actor.gen.go`（即使含指针接收者结构体）零误报；
   - `r42/internal/phasegate/domain` 中 `valid.go`（含 `t1.After(t2)`、`errors.New("...")`、`nib/model`、`log/slog`、`net/url`）与 `valid_test.go` 零告警；
   - `r42/internal/other` 非目标包零告警。

### 3.2 对抗与边界测试（`TestHookspurity_Adversarial`）
- **Probe 1（别名导入与嵌套闭包）**：在 `bad.go` 中以包别名（`import t "time"; t.Now()`）及函数内部闭包 `func() { go work() }` 触发 `HP004`/`HP001`，证明基于 `go/types` 语义解析而非文本前缀匹配。
- **Probe 2（路径段边界与子包碰撞）**：单测 `ClassifyImportViolation`，断言 `github.com/lonegunmanb/sofa/nib/model`、`net/url`、`net/netip`、`log/slog` 放行，而 `github.com/lonegunmanb/sofa/nib/blob/s3`、`.../nib/sandbox`、`.../nib/sandbox/runtime`、`.../nib/turnrt`、`.../nib/actorrt`、`.../nib/client`、`net/http`、`os/exec` 均精准返回 `HP002`。
- **Probe 3（哨兵错误被重新赋值或取地址防绕过）**：在 `bad.go` 声明 `var ErrBad = errors.New("x")` 并在包内函数执行 `ErrBad = nil` 与 `_ = &ErrBad`，断言触发 `HP003`（非自盲白名单）。
- **Probe 4（`_test.go` 与外部 `_test` 包豁免）**：由 `r42/internal/phasegate/domain/valid_test.go`（含 `sync.Mutex` 与 `time.Now()`）验证目标包内测试文件不触发误报。
- **Probe 5（独立 `t.TempDir()` 真实 CLI 正反双控边界，规避全仓重复加载超时与自盲假绿）**：先将 `tools/hookspurity/cmd/hookspurity` 编译至 `t.TempDir()` 单一二进制（或使用 `cmd.Dir` 指向 `t.TempDir()` 的轻量合成 mini-module，绝不使用 `t.Chdir`），分别对合成的违规 `internal/actor/bad/domain`（断言**非零退出码且 stderr 含 `[HP001]`–`[HP005]`**）与合法 `internal/phasegate/domain`（断言**退出码 `0`**）执行真实命令行验收。

---

## 4. 验收门禁

1. `go test -race -count=1 ./tools/hookspurity/...` 全绿且耗时远低于 `15s`。
2. `go run ./tools/hookspurity/cmd/hookspurity ./...` 在仓库根目录退出码 `0`。
3. `go run ./scripts/check-go-quality.go --full` 输出中确认 `hookspurity:` 阶段已自动激活并通过，且整体退出码 `0`、`deadcode` 零新增告警。
