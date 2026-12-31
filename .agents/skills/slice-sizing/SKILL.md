---
name: "slice-sizing"
description: "Quantitative effort estimation and split-gating (SWU: Slice Work Units) for r42 feature specs and stage slice blueprints in specs/ and docs/stage*/. Use when drafting, reviewing, auditing, or splitting slice specifications to prevent oversized slices (SWU > 12) before implementation."
---

# Slice Sizing — SWU 量化评估与拆分门禁

在 `r42` 中，**文档字数**和**修改文件数**都不能反映真实开发量：一个看似只有几个文件的分片完全可能把多个独立子系统和复杂的形式化/协议状态机压成一行描述，导致开发 Agent 触发上下文溢出或跨分片返工。

本 skill 提供一套 2 分钟内可算完的 **SWU（Slice Work Units）五维打分法** 与 **30 秒红旗速查**，用于在起草、评审或批量审计 `docs/stage*/` 或 `specs/<###-feature>/` 分片文档时量化开发量级并执行硬拆分门禁。

---

## 1. 30 秒红旗速查（打分前先过一遍）

若一个分片文档命中以下**任意 2 条**，无需细算，大概率已超标，应直接进入拆分：

1. **“伪少文件”压缩味**：`精确修改文件清单` 中出现 `*.go` 通配符，或**单个文件行的修改范围里用顿号/逗号并列了 ≥ 3 个独立子系统**。
2. **标题双主体味**：标题或唯一目标用“与 / 及”同时绑定 **≥ 2 个独立重型执行体、Actor 或外部守护进程**（如 `OperatorActor` 与 `RunActor`、`r42-executor` 与 `RunActor` 控制面）。
3. **“存量职责承接”黑洞味**：用一两句话概括“承接 XX 存量职责 / 全面切换”，但未盘点背后存量代码的非测试行数（LOC）。旧模块每 1500 行逻辑做一次新 SPI 适配，本身就是 1 个独立分片的体量。
4. **验收维度 ≥ 4 项正交行为**：验收标准要求同时验证 4 种以上互不相关的核心机制。

---

## 2. SWU 五维量化打分法

总分公式：

```text
SWU = C + B + L + S + G
```

| 维度 | 统计口径 | 计分规则 |
| :--- | :--- | :--- |
| **C：独立能力点** (`Capabilities`) | 数规格中**叶级**独立功能点（按顿号/分句拆开，不算大标题） | 每个 `+1`（健康值 `1–3`，红线 `≥ 6`） |
| **B：外部接口/SPI 边界** (`Boundaries`) | 数需要对接的独立 SPI、Actor RPC、`nib` Runtime 子能力、跨进程/双模式入口 | 每个 `+1`（健康值 `1–3`，红线 `≥ 5`） |
| **L：承接/改造存量体量** (`Legacy Surface`) | 统计涉及“承接/改造/替换”的目标包非测试代码总行数（LOC） | `< 500`=`0`；`500–1500`=`1`；`1500–4000`=`3`；`> 4000`=`6` |
| **S：状态机/异常恢复路径** (`State & Failure Modes`) | 数必须写单测覆盖的独立循环、围栏、重试、并发或恢复分支 | 每条 `+1`（健康值 `0–2`，红线 `≥ 4`） |
| **G：跨层/重门禁加权** (`Gate Multiplier`) | 是否涉及 `specgen`+TLA+（`scripts/verify-tla.go`）、真实 `daprd`/容器 TLC 集成或跨进程 E2E | 单包纯逻辑 `+0`；跨层/重门禁 `+2` |

### 快速测量 `L`（存量非测试 Go 行数）

在评估涉及存量迁移/改造的分片时，**必须**先查目标包的实际非测试代码行数（例如 `internal/cli` 约 7.7k LOC、`internal/research` 约 4.0k LOC、`internal/tool` 约 2.7k LOC），禁止凭感觉估算：

```powershell
Get-ChildItem -Recurse internal/research, internal/workflow -Filter *.go -ErrorAction SilentlyContinue |
  Where-Object { $_.Name -notlike '*_test.go' } |
  Get-Content | Measure-Object -Line
```

---

## 3. 分级阈值与硬门禁

| 级别 | SWU 区间 | 预估 Diff 体量 | 处理要求 |
| :---: | :---: | :--- | :--- |
| **S（理想）** | `≤ 8` | ~300–1000 LOC | 理想粒度，单轮基本可一次通过独立评审 |
| **M（上限）** | `9 – 12` | ~1000–2000 LOC | 单分片可接受上限，需确认无隐蔽的 `L` 或 `*.go` 通配 |
| **L（高危）** | `13 – 17` | ~2000–3500 LOC | 极易触发上下文压缩与多轮返工，**建议拆为 2 片** |
| **XL（超标）** | `≥ 18` | > 3500 LOC | **禁止进入实现**，必须先拆分至每片 `SWU ≤ 12` |

### 强制写入分片头部的工作量预算栏

```markdown
> **工作量预算**：`C=3, B=2, L=1 (≈900 LOC), S=2, G=0 => SWU=8`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）
```

---

## 4. 标准拆分原则（当 `SWU > 12` 时）

拆分后的每个子分片必须保持**独立可编译、`go run ./scripts/check-go-quality.go` 全绿、且 `SWU ≤ 12`**：

1. **按子系统 / Actor 解耦**：绝不把两个重型业务 Actor（如 `OperatorActor` 与 `RunActor`）或控制面与 `r42-executor` 数据面混塞在同一分片。
2. **先骨架闭环，后扩展交互**：先做最小主链路（例如执行器 `Handshake` + `ExecutorSchema` 骨架），再在下一分片叠加 `TurnGate` / typed tools / 沙箱网络隔离。
3. **模型变更（TLA+）与外围控制面解耦**：涉及 `contracts/actors/*_spec.go` + `scripts/verify-tla.go` 的分片单独切出，不与大规模 REST / CLI / MCP 装配混在同一片。
4. **禁止遗留 `*.go` 通配清单**：拆分后每片 `精确修改文件清单` 必须精确到具体文件名，且单行描述不超过 2 个子能力。
