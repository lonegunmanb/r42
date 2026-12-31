# Stage 2 实施分片总览（HCL v2、插件锁文件、自包含 `.r42plan` 与非阻塞求值）

> **上位规范**：[.specify/memory/constitution.md](../../.specify/memory/constitution.md)、[docs/hcl-contract.md](../hcl-contract.md)、[docs/roadmap.md](../roadmap.md)。
> **前置阶段**：[Stage 0](../stage0/README.md)、[Stage 1](../stage1/README.md)

Stage 2 在 100% 兼容存量 v1 `.r42.hcl` 零声明配置的前提下，补齐 `sandbox` / `harness` / `qc { revise_triage {} }` / `ContextGovernor` / `tolerations` HCL v2 契约、多平台 `.r42/plugins.lock.json` 验签、离线自包含 `.r42plan` v2 归档、毫秒级无 I/O `applyeval` 求值引擎与节点级 `diverge` 覆写引擎。

---

## 分片清单与依赖拓扑

| 分片 | 文档 | 唯一交付目标 | 工作量（SWU） | 独立评审 |
| :---: | :--- | :--- | :---: | :---: |
| **011a** | [011a-hcl-sandbox-harness-and-defaults-core.md](011a-hcl-sandbox-harness-and-defaults-core.md) | `sandbox` / `harness` 顶层块（`golden.SingleValueBlock` + `PlanBlock`）与无环叶子包 `internal/config/defaults.go` 三态正交默认推导纯核 | `7`（S） | `APPROVED` |
| **011b** | [011b-research-spec-v2-wiring-and-postplan-defaults.md](011b-research-spec-v2-wiring-and-postplan-defaults.md) | `internal/research/spec` 静态/动态 `research` v2 属性、`collection {}` 嵌套块与三态 `OptionalRef` 解码 | `8`（S） | `APPROVED` |
| **011c** | [011c-executor-postplan-defaults-and-snapshot-wiring.md](011c-executor-postplan-defaults-and-snapshot-wiring.md) | `executor` 顶层块注册、Root 专属 Post-Root-Plan 递归不可变 Plan 重建与 `ResearchPlan`/`DynamicResearchPlan` 快照冻结 | `9`（M） | `APPROVED` |
| **012** | [012-hcl-revise-triage-and-context-governor.md](012-hcl-revise-triage-and-context-governor.md) | `qc { revise_triage {} }`（两阶段继承、禁 `enabled`、`collection_qc` 禁用）、`ContextGovernor` 三参数与异构 `tolerations` | `12`（M） | `APPROVED` |
| **013** | [013-init-plugin-lockfile.md](013-init-plugin-lockfile.md) | 复用 `nib/harness` 落地 `r42 init` 远端插件多平台验签与 `.r42/plugins.lock.json` 事务落盘 | `8`（S） | `APPROVED` |
| **014** | [014-r42plan-v2-archive-and-tiered-vars.md](014-r42plan-v2-archive-and-tiered-vars.md) | 确定性自包含 `.r42plan` v2 `tar.gz` 归档、`VerifyHarnessLocks`、无环零明文守卫与三级变量/`fork` 合并 | `9`（M） | `APPROVED` |
| **015** | [015-nonblocking-applyeval-engine.md](015-nonblocking-applyeval-engine.md) | `internal/applyeval` 零 I/O 纯函数集、静态环检测 `locals`、五步延迟/动态研究求值、`s3_folder` 绑定与 `output` 求值 | `8`（S） | `APPROVED` |
| **016** | [016-diverge-hcl-export-and-override-eval.md](016-diverge-hcl-export-and-override-eval.md) | `internal/diverge` 节点级零明文 `self.<attr>` HCL 导出、Terraform Override `merge`/`replace`（含 `self.qc.revise_triage`）与克隆子图划分 | `9`（M） | `APPROVED` |

```mermaid
flowchart LR
    S0["Stage 0 (001-004)"] --> S11a["011a sandbox/harness & defaults"]
    S11a --> S11b["011b research/spec v2 & tri-state"]
    S11b --> S11c["011c executor post-root-plan"]
    S11c --> S12["012 revise_triage & ContextGovernor"]
    S11a --> S13["013 init plugins.lock.json"]
    S11c --> S14["014 .r42plan v2 archive & vars"]
    S13 --> S14
    S12 --> S15["015 non-blocking applyeval"]
    S14 --> S15
    S15 --> S16["016 diverge HCL export & override"]
```

---

## Stage 2 退出标准（Exit Criteria）

1. 全部存量 v1 `.r42.hcl`（零 `sandbox`/`harness` 声明）与旧版 v1 裸 JSON `.r42plan` 均零改动通过 Plan 与解码回归。
2. `r42 init` 可离线/注入假抓取器验证多平台 `.r42/plugins.lock.json`，`.r42plan` v2 归档满足字节级确定性、防篡改/防路径穿越/防解压炸弹、`*.r42vars` 排除与零明文凭据守卫。
3. `internal/applyeval` 与 `internal/diverge` 100% 零宿主磁盘 I/O 与壁钟依赖，通过全量单测与 `go run ./scripts/check-go-quality.go --full` 退出码 `0`。
