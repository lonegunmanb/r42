# 阶段零（Stage 0）开发总纲：工程质量底座、`sofa/nib` 依赖接入与形式化工具链闭环（`001`–`004`）

> **上位设计真源**：[.specify/memory/constitution.md](../../.specify/memory/constitution.md)（`v1.0.0`）、[docs/architecture-contract.md](../architecture-contract.md)、[docs/hcl-contract.md](../hcl-contract.md) 与 [docs/roadmap.md](../roadmap.md)。
> **审查状态**：Stage 0 全部 **4 个微切片（`001`–`004`，全部 `SWU <= 12`）** 均已逐片通过独立对抗性设计审查并达成 **`VERDICT: APPROVED`**。
> **面向开发 Agent 的强制阅读说明**：在为任一切片执行 `/speckit-specify`、`/speckit-plan`、`/speckit-tasks` 或 `/speckit-implement` 前，必须完整通读本总纲与对应编号蓝图，严禁跨片合并、严禁在 `cmd/` 下新增除 `cmd/r42` 之外的二进制、严禁导入 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}`。

---

## 一、 依赖拓扑图

```mermaid
flowchart LR
    S001["001: Go 1.27 + sofa/nib 依赖\ninternal/brand 与边界防火墙\n(SWU = 9 · APPROVED)"]
    S002["002: tools/hookspurity\nHP001-HP005 与 Gatekeeper 接线\n(SWU = 9 · APPROVED)"]
    S003["003: tools/tla2tools + tools/specgen\n与 scripts/verify-tla.go 管线\n(SWU = 10 · APPROVED)"]
    S004["004: formallock 适配、refticket 夹具\nMemHarness 与容器 TLC 正负控总验收\n(SWU = 11 · APPROVED)"]

    S001 --> S002 --> S003 --> S004
```

---

## 二、 切片 SWU 量化预算与审查总表

| 切片 | 蓝图文档 | C | B | L | S | G | SWU | 等级 | 前置依赖 | 独立设计审查 |
| :---: | :--- | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :---: | :---: |
| **`001`** | [001-go127-nib-module-and-boundary-gate.md](./001-go127-nib-module-and-boundary-gate.md) | 3 | 2 | 0 | 2 | 2 | **9** | M | 无 | `APPROVED` (R2) |
| **`002`** | [002-hookspurity-analyzer-and-gate-wiring.md](./002-hookspurity-analyzer-and-gate-wiring.md) | 3 | 2 | 0 | 4 | 0 | **9** | M | `001` | `APPROVED` (R2) |
| **`003`** | [003-specgen-driver-and-tlc-verify-pipeline.md](./003-specgen-driver-and-tlc-verify-pipeline.md) | 3 | 3 | 0 | 2 | 2 | **10** | M | `001`, `002` | `APPROVED` (R2) |
| **`004`** | [004-stage0-formal-fixture-and-gatekeeper-acceptance.md](./004-stage0-formal-fixture-and-gatekeeper-acceptance.md) | 4 | 2 | 0 | 3 | 2 | **11** | M | `001`, `002`, `003` | `APPROVED` (R2) |

---

## 三、 Stage 0 总验收退出门禁

1. **依赖与封装红线**：`go.mod` 升级至 Go `1.27.3` 且在干净 `GOPROXY` 下通过 `go mod tidy && go mod verify`（无本地 `replace`）；`.golangci.yml` `depguard` + `tests/arch/boundary_test.go` 守卫零 `CGo`、零 `sofa/{internal,cmd,tools,pkg}` 导入、顶层 `cmd/` 唯一 `cmd/r42`。
2. **纯域与形式化工具链真实闭环**：`tools/hookspurity`（`HP001`–`HP005`）、`tools/tla2tools`（SHA-256 锁定）、`tools/specgen`（封装 `nib/specgen` + `nib/tlcrunner`）、`tools/formallock`（识别 `Runner.Verify` + `SmartRunner.Execute`/`LoadLock`）与 `scripts/verify-tla.go` 均经参考夹具 `refticket` 跑通离线 `go.work` `MemHarness` 闭环及真实 TLC 0s 缓存跳过 + 安全/活性双负控变异测试。
3. **统一质量总门禁**：`go run ./scripts/check-go-quality.go --full --all-tla -enforce-pending-impl` 全 5 阶段绿灯退出码 `0`、`deadcode` 零新增白名单、`actionlint` 零报错。
