# 分片 011a：HCL `sandbox` / `harness` 顶层块与三维度正交默认推导纯核

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、II、V、VI）与 [docs/hcl-contract.md](../hcl-contract.md)（§1、§2.2）。
> **所属阶段**：Stage 2（HCL v2、插件锁文件、自包含 `.r42plan` 与非阻塞求值 · 第 1 片，由原 `011` 按 `SWU <= 12` 拆分）
> **前置依赖**：Stage 0（`001`–`004`）
> **工作量预算**：`C=3 (internal/sandbox 顶层块与隐式宿主规格 / internal/harness 顶层块与隐式 copilot 规格 / internal/config/defaults.go 三态 OptionalRef 与 0-1->=2 正交推导纯核), B=1 (github.com/lonegunmanb/golden SingleValueBlock + PlanBlock 契约边界), L=0 (纯新增包 + 叶子包 internal/config 382 LOC < 500), S=3 (0/1/>=2 推导与三态 Unset/ExplicitNull/Address / sandbox runtime-image-network-mount 约束 / harness source-version-signature 约束), G=0 (纯 Go 单元测试，零 TLA+/容器 E2E) => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：构建 `r42` v2.0.0 新增的两个顶层 HCL 块（`sandbox`、`harness`）与无循环依赖的三维度正交默认推导纯核（将 `internal/research/spec` 与 `internal/executor`/`internal/module/spec` 的注册和 Plan 后置装配留给分片 `011b`）：
  1. **`sandbox "<name>"` 顶层块（新建 `internal/sandbox/`，安全导入叶子包 `internal/config` 复用隐式地址常量，零环依赖）**：
     - `spec.go`：定义不可变值模型 `Spec`（含防御性深拷贝方法 `Clone() Spec`）、`ImplicitHostSandboxSpec()`（`Address = config.ImplicitHostSandboxAddress`、`Runtime = "host"`、`Network = "host"`、`Implicit = true`），以及 `MountSpec{Source string, Target string, ReadOnly bool}`、`ResourcesSpec{CPUs string, Memory string, Device []string}`、`ConstraintSpec{Key string, Op string, Values []string}`、`AffinitySpec{Key string, Op string, Values []string, Weight int}`；
     - `schema.go`：`SandboxBlock` 实现 `golden.SingleValueBlock` + `golden.PlanBlock`（严格对齐 `internal/provider/schema.go`：`BlockType() == "sandbox"`、`Type() == ""`、`AddressLength() == 2`、`CanExecutePrePlan() == false`），提供 Plan 后只读访问器 `SandboxSpec() Spec`（返回防御性拷贝），并在 `ExecuteDuringPlan()` 校验：
       - `runtime`：必填枚举 `"host"` | `"podman"` | `"docker"` | `"nerdctl"` | `"katacontainer"` | `"gvisor"`；
       - `image`：`runtime != "host"` 时必填非空；`runtime == "host"` 时若填写返回诊断错误；
       - `network`：`runtime == "host"` 时默认 `"host"`，且若显式填写 `"bridge"` 或 `"none"` 返回诊断错误；容器 `runtime != "host"` 时默认 `"bridge"`，允许 `"bridge"` | `"none"` | `"host"`（所有阶段统一遵守，严禁强制覆写）；
       - `mount`（`0..N` 块）：`runtime == "host"` 时禁止声明 `mount`（返回诊断错误）；容器运行时校验 `source` 非空、`target` 非空、`read_only` 可选布尔（默认 `false`），且同块内不得存在重复 `target` 挂载点；
       - `resources`（最多 1 块）：`cpus string`、`memory string`、`device []string`（均可选，非空字符串）；
       - `constraint`（`0..N` 块）：`key` 非空，`op ∈ {"eq", "neq", "in", "not_in", "exists"}`，`op != "exists"` 时 `values` 非空、`op == "exists"` 时 `values` 必须为空；
       - `affinity`（`0..N` 块）：`key` 非空，`op ∈ {"eq", "neq", "in", "not_in", "exists"}`，`op != "exists"` 时 `values` 非空、`op == "exists"` 时 `values` 必须为空，`weight` 可选整数（默认 `1`、范围 `[1, 100]`）；
       - `Value() cty.Value` 导出稳定只读 `cty.ObjectVal`（必含 `address`、`kind: "sandbox"`、`name`、`runtime`、`image`、`network`，对齐 `internal/research/spec/config.go` `referenceIdentity` 契约）。
  2. **`harness "<name>"` 顶层块（新建 `internal/harness/`，安全导入叶子包 `internal/config` 复用隐式地址常量）**：
     - `spec.go`：定义不可变值模型 `Spec`（含防御性深拷贝 `Clone() Spec`）与 `ImplicitCopilotHarnessSpec()`（`Address = config.ImplicitCopilotAddress`、`Name = "copilot"`、`LocalDiscovery = true`、`Implicit = true`）；
     - `schema.go`：`HarnessBlock` 实现 `golden.SingleValueBlock` + `golden.PlanBlock`（`BlockType() == "harness"`、`Type() == ""`、`AddressLength() == 2`、`CanExecutePrePlan() == false`），提供 Plan 后只读访问器 `HarnessSpec() Spec`（返回防御性拷贝），校验：
       - `source` + `version`：必须成对出现或同时省略（仅填其一报错）；两者均省略时置 `LocalDiscovery = true`；
       - `signature`：可选，默认 `"auto"`，允许 `"auto"` | `"attestation"` | `"pgp"` | `"none"`；
       - `signing_key`：`signature == "pgp"` 时必填非空；`signature == "none"` 或 `signature == "attestation"` 时若填写返回诊断错误；`signature == "auto"` 时允许省略或提供可选 PGP 备选公钥；
       - `env_refs`：`map(string)`（仅存托管 Secret 键名引用；键名与非空 Secret 引用值均不得为空串或 null）；
       - `options`：可选 `cty.Value`（省略或 null 视为空 map，非 object/map 类型返回诊断错误），解码为 JSON 规范化 `map[string]any`，Plan 期若包含 unknown 值直接返回诊断错误；
       - `Value() cty.Value` 导出稳定只读 `cty.ObjectVal`（必含 `address`、`kind: "harness"`、`name`、`source`、`version`、`signature`、`local_discovery`）。
  3. **无环叶子包默认推导纯核（`internal/config/defaults.go`）**：
     - **严禁在 `internal/config` 导入 `internal/sandbox`、`internal/harness`、`internal/research/spec` 或 `internal/module/spec`**（保持 `internal/config` 为零环叶子包）；
     - 定义唯一真源常量 `ImplicitHostSandboxAddress = "sandbox.__implicit_host__"` 与 `ImplicitCopilotAddress = "harness.__implicit_copilot__"`；
     - 冻结三态引用类型与 5 个 DTO 结构：
       - `RefState`（`RefUnset` / `RefExplicitNull` / `RefAddress`）与 `OptionalRef{State RefState, Address string}`；
       - `RootDefaultsCatalog{HarnessAddrs []string, SandboxAddrs []string, ProviderAddrs []string}`；
       - `ExecutionTargetRefs{Harness OptionalRef, Sandbox OptionalRef, ModelProvider OptionalRef}`；
       - `ResolvedExecutionRefs{HarnessAddr string, SandboxAddr string, ModelProviderAddr string}`；
       - `ResolvedPhaseRefs{HarnessAddr string, ModelProviderAddr string, Model string}`；
       - `PhaseOverrideRefs{Harness string, ModelProvider OptionalRef, Model string}`（子阶段 `harness` 不可显式清空为 `null`，以空串表示未覆盖、非空串表示覆盖）；
     - 纯函数契约：
       - `ResolveExecutionDefaults(root RootDefaultsCatalog, target ExecutionTargetRefs) (ResolvedExecutionRefs, error)`：
         - 对三维度统一校验：`State == RefAddress` 时 `Address` 必须非空（否则返回校验错误，非空地址信任 `golden` 前置引用解析）；
         - `harness` 与 `sandbox`：`State == RefExplicitNull` 直接返回校验错误（执行体必须绑定 `harness` 与 `sandbox`）；`RefUnset` 时按 `0` → 隐式默认常量、`1` → 唯一候选、`>= 2` → 返回包含有序去重全部候选地址的清晰错误；
         - `model_provider`：`RefExplicitNull` 显式豁免返回 `""`；`RefUnset` 时按 `0` → `""`、`1` → 自动继承、`>= 2` → 返回包含全部候选地址的清晰错误；
       - `ResolvePhaseOverride(parent ResolvedPhaseRefs, override PhaseOverrideRefs) ResolvedPhaseRefs`：严格区分 `override.ModelProvider` 的 `RefUnset`（继承父级 `research`）与 `RefExplicitNull`（显式清空为空串，绝不回退继承父级）；`override.Harness`/`override.Model` 非空时覆盖父级。
- **严禁触碰的禁区**：
  - 严禁在本片修改 `internal/research/spec`、`internal/executor` 或 `internal/module/spec`（留给分片 `011b`）；
  - 严禁在 `internal/config` 新增任何指向业务块的注册函数（避免循环依赖与 `deadcode` 告警）；
  - 严禁在本片实现 `revise_triage`、`plugins.lock.json` 或 `.r42plan` 打包（分属 `012`–`014`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/sandbox/spec.go` | `sandbox.Spec`、`Mount`/`Resources`/`Constraint`/`Affinity` 值类型、`Clone()` 与 `ImplicitHostSandboxSpec()` |
| Create | `internal/sandbox/schema.go` | `SandboxBlock`（`golden.SingleValueBlock` + `golden.PlanBlock`）校验、`SandboxSpec()` 与 `Value()` 导出 |
| Create | `internal/sandbox/schema_test.go` | 覆盖 6 种 `runtime`、`host`/容器 `network`/`image`/`mount` 规则、`resources`/`constraint`/`affinity` 与 `SandboxSpec()`/`ImplicitHostSandboxSpec()` 深拷贝隔离 |
| Create | `internal/harness/spec.go` | `harness.Spec` 值类型、`Clone()` 与 `ImplicitCopilotHarnessSpec()` |
| Create | `internal/harness/schema.go` | `HarnessBlock`（`golden.SingleValueBlock` + `golden.PlanBlock`）校验、`HarnessSpec()` 与 `Value()` 导出 |
| Create | `internal/harness/schema_test.go` | 覆盖 `source`/`version` 成对、`signature`/`signing_key` 组合、`env_refs`/`options` 校验与 `HarnessSpec()`/`ImplicitCopilotHarnessSpec()` 深拷贝隔离 |
| Create | `internal/config/defaults.go` | 隐式地址常量、三态 `OptionalRef`、5 个 DTO、`ResolveExecutionDefaults` 与 `ResolvePhaseOverride` |
| Create | `internal/config/defaults_test.go` | 表驱动全组合单测与 5 探针 `TestExecutionDefaults_Adversarial` |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **`internal/sandbox` 与 `internal/harness` 单测（确保 `deadcode -test` 零 allowlist 全覆盖）**：
   - 通过 `golden.InitConfig` + `golden.RunPlan` 验证合法配置导出含 `address` 与 `kind` 的 `cty.ObjectVal`，且直接调用并断言 `SandboxSpec()`、`HarnessSpec()`、`ImplicitHostSandboxSpec()`、`ImplicitCopilotHarnessSpec()` 及其防御性深拷贝（修改返回 slice/map 不污染 block 内部状态）；
   - 覆盖全部非法组合：`host` 填 `image`/`network="none"`/`mount`、容器缺 `image`、重复 `mount.target`、`constraint`/`affinity` `op=="exists"` 非空 `values` 或其他 `op` 空 `values`、`affinity.weight` 越界、单写 `source`/`version`、`pgp` 缺 `signing_key`、`none`/`attestation` 填 `signing_key`、`env_refs` 空键/空值、`options` 非 object/map 或含 unknown 值。
2. **`TestExecutionDefaults_Adversarial`（5 探针）**：
   - Probe 1：三维度全 `0` → 精确落入 `ImplicitCopilotAddress` + `ImplicitHostSandboxAddress` + 空 `model_provider`；
   - Probe 2：`1` 个 `model_provider` 时同批次 `targetA(RefUnset)` 自动继承、`targetB(RefExplicitNull)` 豁免继承，互不串扰；
   - Probe 3：`harness`/`sandbox` 传入 `RefExplicitNull` 或空 `RefAddress` 均返回明确错误；`>= 2` 个候选缺显式引用时错误消息包含有序去重的全部候选名；
   - Probe 4：子阶段覆盖链（`research` → `collection` / `collection_qc` / `qc`）仅覆盖 `model` 或 `harness` 时其余维度精确继承；
   - Probe 5：子阶段显式 `RefExplicitNull` 清除 `model_provider` 时绝不回退继承父级 `research.model_provider`。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/sandbox/... ./internal/harness/... ./internal/config/...` 全绿（支持 CGO/gcc 环境时自动附带 `-race`，统一由 `check-go-quality.go` `raceSupported()` 判定）。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`（零 `deadcode` 告警、零 `deadcode-allowlist.txt` 新增、无循环依赖）。
