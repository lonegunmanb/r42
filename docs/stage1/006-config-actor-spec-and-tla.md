# 分片 006：`ConfigActor("global")` 加密 Secret 与三级输入变量规约（Go + TLA+ 模型先行）

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle III & V）与 [docs/architecture-contract.md](../architecture-contract.md)（§2.1）。
> **所属阶段**：Stage 1（TLA+ 模型先行：四大控制面 Actor 与四阶段研究状态机 · 第 2 片）
> **前置依赖**：Stage 0（`001`–`004`）
> **工作量预算**：`C=3 (internal/actor/config/domain 纯状态与双模式/三级变量规约 / contracts/actors/config_spec.go 与 internal/actor/gen/config 双端生成 / 只读 proofs.lock.json 校验与双负控变异), B=2 (nib/actorspec + nib/actorrt.MemHarness 边界 + tools/specgen/tlcrunner 边界), L=0 (纯新增包，零存量业务包改写), S=3 (Secret 增删改与 Mode 一次性冻结及双模式裁决 / global>project>run 三级变量合并与单调敏感标 / DeleteRunScope 墓碑与共享作用域隔离), G=2 (真实 TLC 模型检验 + proofs.lock.json + hookspurity + formallock) => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：以 TLA+ 模型先行方式定义并生成 `r42` 全局配置托管 Actor **`ConfigActor("global")`**，负责加密 Secret 元数据/密文账本（`r42 secret set/list/delete`）与三级输入变量（`global` / `project` / `run`，支撑 `fork` 与零明文 `.r42plan`），并在纯域层固化 `--dev` 环境变量回退与集群模式 Fail-Closed 的严格边界：
  1. **纯域状态核（`internal/actor/config/domain/`，100% 通过 `tools/hookspurity` `HP001`–`HP005`）**：
     - **Secret 账本（`secret.go`）**：以 `SecretKey` 索引加密记录 `SecretRecord{Key, CiphertextB64, KeyVersion, Revision, UpdatedAtUnix}`；
       - 键名校验函数 `ValidateSecretKey(key string) error` **必须使用纯 ASCII 字节循环**校验 `^[A-Za-z_][A-Za-z0-9_]*$`，**严禁在 `domain/` 中使用 `regexp.MustCompile` 或任何包级 `var` 正则变量**（满足 `HP003`）；
       - `UpdatedAtUnix int64` **必须由调用方通过请求载荷注入**，严禁在 `domain/` 或 `logic.go` 中调用 `time.Now()`（满足 `HP004`）；
       - 加解密操作由外部 `Effects` / 宿主加密器完成，**纯域仅持有已加密密文与元数据，绝不落盘明文、绝不把密文或明文写入错误消息或 Outbox 事件**；
     - **双模式 Secret 解析纯裁决（`secret.go`）**：`ResolveSecretDecision(mode, storedRecordExists, envFallbackPresent)` 接收运行模式 `Mode ∈ {"DEV", "CLUSTER"}`（`"UNSET"` 时返回 `ErrModeUnset`），返回确定性裁决 `USE_STORED | USE_DEV_ENV_FALLBACK | ERR_NOT_FOUND`——**集群模式（`Mode == "CLUSTER"`）严格 Fail-Closed（绝不回退 `os.Getenv`）；单机 `--dev`（`Mode == "DEV"`）仅在 `ConfigActor` 未登记该 key 时允许回退读 server 进程环境变量**（已登记时永远以 `ConfigActor` 托管值为准）；
     - **三级输入变量合并与 Run 墓碑（`vars.go`）**：每层各自维护 `map[string]VarEntry{Key, ValueJSON, Sensitive, Revision}`；
       - 合并时严格按 `run` 覆盖 `project` 覆盖 `global`；
       - `Sensitive` 遵循**严格单调 OR（`merged.Sensitive = lower.Sensitive || upper.Sensitive`）**，不允许高层覆盖将底层已标记为 sensitive 的变量静默降级为明文（与 `golden`/Terraform 敏感语义一致）；
       - `runID` 为一次性作用域：`DeleteRunScope(runID)` 清除目标 `runID` 的活跃变量并将 `runID` 写入墓碑集（重复删除幂等返回成功），且绝不触碰 `global` 与 `project` 作用域；此后若再对已墓碑化的 `runID` 调用 `SetVars(scope="run")` 必须返回哨兵错误 `ErrRunScopeDeleted`；
     - 所有结构体数据模型仅用值接收者或自由函数（`HP005` 合规）。
  2. **形式化规约与双端生成（`contracts/actors/config_spec.go` → `internal/actor/gen/config` + `verification/tla/generated/Config.{tla,cfg}`）**：
     - 指令头：`//sofa:actor name=Config type=ConfigActor package=config domain_type=ConfigDomain`（采用标准 Dapr Actor 运行时 `nib/actorrt`，持久化经 `PersistedEnvelope` 单键原子保存）；
     - **精确有限模型与一一对应 `//tla:bound Max<Field>`**（控制 TLC 状态图 `<= 50k` 态，验证 `< 10s`）：
       - `//tla:model_set SecretKeys = {k1, k2}`
       - `//tla:model_set Runs = {r1, r2}`
       - `//tla:model_set Modes = {DEV, CLUSTER}`
       - `//tla:model_set Scopes = {GLOBAL, PROJECT, RUN}`
       - `//tla:bound MaxRevision = 3`
       - `ConfigCtrl` 字段（全部动作内对 map 的读写必须使用 `actorspec.MapGet`/`actorspec.MapSet`/`actorspec.MapDelete`）：
         - `Mode string` (`tla:"kind=Scalar, values={UNSET,DEV,CLUSTER}"`，初始为 `"UNSET"`，经一次性动作 `ConfigureMode` 冻结为 `"DEV"` 或 `"CLUSTER"`，确保 TLC 同时穷举两种模式子图）
         - `Revision int` ↔ `//tla:bound MaxRevision = 3`
         - `SecretPresent map[string]bool` (`tla:"kind=Map, elem=SecretKeys"`)
         - `GlobalVarPresent bool`、`GlobalVarSetOnce bool`
         - `ProjectVarPresent bool`、`ProjectVarSetOnce bool`
         - `RunScopePresent map[string]bool` (`tla:"kind=Map, elem=Runs"`)
         - `RunScopeDeleted map[string]bool` (`tla:"kind=Map, elem=Runs"`，单调墓碑集)
         - `LastResolveMode string` (`tla:"kind=Scalar, values={NONE,STORED,DEV_FALLBACK,DENIED}"`)
     - **显式 `//sofa:rpc` 动作清单与请求字段命名约束**（请求字段严格命名 `SecretKey` ↔ `SecretKeys`、`RunID` ↔ `Runs`，以匹配 `nib/specgen` 的 `requestFieldDomain` 自动映射）：
       1. `OnConfigureMode` (`//sofa:rpc method=ConfigureMode req=ConfigureModeRequest resp=*ConfigureModeAck`)：`s.Require(ctrl.Mode == "UNSET")`，`req.Mode ∈ {"DEV", "CLUSTER"}`，一次性写入 `ctrl.Mode`；
       2. `OnSetSecret` (`//sofa:rpc method=SetSecret req=SetSecretRequest resp=*SetSecretAck`，含 `SecretKey string`)：`s.Require(ctrl.Mode != "UNSET")`，设 `SecretPresent[req.SecretKey] = true` 且 `ctrl.Revision = ctrl.Revision + 1`（禁止 `++` 自增，`nib/specgen` `StageIncDec` 无 TLA+ 翻译；严禁把 TLA+ 边界 `ctrl.Revision < 3` 写进 `s.Require`，由 `//tla:bound MaxRevision = 3` 自动 `ClampMaxRevision` 限定模型态空间）；
       3. `OnDeleteSecret` (`//sofa:rpc method=DeleteSecret req=DeleteSecretRequest resp=*DeleteSecretAck`，含 `SecretKey string`)：`s.Require(ctrl.Mode != "UNSET")`，设 `SecretPresent[req.SecretKey] = false`（幂等）；
       4. `OnListSecrets` (`//sofa:rpc method=ListSecrets readonly=true req=ListSecretsRequest resp=*ListSecretsResp`)：只读元数据列表；
       5. `OnResolveSecret` (`//sofa:rpc method=ResolveSecret req=ResolveSecretRequest resp=*ResolveSecretResp`，含 `SecretKey string`, `EnvFallbackPresent bool`)：`s.Require(ctrl.Mode != "UNSET")`，若 `SecretPresent[req.SecretKey]` 则 `LastResolveMode = "STORED"`；否则若 `ctrl.Mode == "DEV" && req.EnvFallbackPresent` 则 `LastResolveMode = "DEV_FALLBACK"`；否则 `LastResolveMode = "DENIED"`；
       6. `OnSetVars` (`//sofa:rpc method=SetVars req=SetVarsRequest resp=*SetVarsAck`，含 `Scope string` [`GLOBAL`/`PROJECT`/`RUN`], `RunID string`)：`s.Require(ctrl.Mode != "UNSET")`；当 `Scope == "GLOBAL"` 置 `GlobalVarPresent = true; GlobalVarSetOnce = true`；当 `Scope == "PROJECT"` 置 `ProjectVarPresent = true; ProjectVarSetOnce = true`；当 `Scope == "RUN"` 守卫 `s.Require(!actorspec.MapGet(ctrl.RunScopeDeleted, req.RunID))` 并置 `RunScopePresent[req.RunID] = true`；`ctrl.Revision = ctrl.Revision + 1`；
       7. `OnResolveVars` (`//sofa:rpc method=ResolveVars readonly=true req=ResolveVarsRequest resp=*ResolveVarsResp`，含 `RunID string`)：只读合并视图；
       8. `OnDeleteRunScope` (`//sofa:rpc method=DeleteRunScope req=DeleteRunScopeRequest resp=*DeleteRunScopeAck`，含 `RunID string`)：`s.Require(ctrl.Mode != "UNSET")`，仅置 `RunScopePresent[req.RunID] = false` 与 `RunScopeDeleted[req.RunID] = true`（幂等）。
     - **4 条单状态安全不变量（严格单语句 `return <expr>`，使用 `actorspec.Implies`/`actorspec.MapForAll`/`actorspec.MapGet`，禁止 Go `for` 循环）**：
       - `Inv_RevisionBounded`：`return ctrl.Revision >= 0 && ctrl.Revision <= 3`；
       - `Inv_ClusterNeverUsesDevFallback`：`return actorspec.Implies(ctrl.Mode == "CLUSTER", ctrl.LastResolveMode != "DEV_FALLBACK")`；
       - `Inv_DeletedRunHasNoActiveVars`：`return actorspec.MapForAll(ctrl.RunScopeDeleted, func(r string, deleted bool) bool { return actorspec.Implies(deleted, !actorspec.MapGet(ctrl.RunScopePresent, r)) })`；
       - `Inv_RunDeletePreservesSharedScopes`：`return actorspec.Implies(ctrl.GlobalVarSetOnce, ctrl.GlobalVarPresent) && actorspec.Implies(ctrl.ProjectVarSetOnce, ctrl.ProjectVarPresent)`（`Init` 时全 `false` 天然为真；任一共享作用域写入后永不被 `DeleteRunScope` 误清）。
     - 使用 `go run ./tools/specgen/cmd/specgen --spec contracts/actors/config_spec.go --go-out internal/actor/gen/config --tla-out verification/tla/generated --verify --update-lock` 生成产物并更新 `verification/tla/generated/proofs.lock.json`。
  3. **Tier-1 `MemHarness` 与 Tier-3 真实 TLC 正负控测试**：
     - `internal/actor/gen/config/actor_test.go`（`package config`）：通过 `nib/actorrt.NewMemHarness()` 验证 `ConfigureMode`、`SetSecret`、`DeleteSecret`、`ResolveSecret`、`SetVars`、`DeleteRunScope`、通过 `harness.StateManager().SimulateDeactivate()` 返回的新 `*MemStateManager` 重建 `ConfigActor` 验证持久化重载，以及通过 `harness.StateManager().FailNextSave = true` 验证写失败零脏写；
     - `internal/actor/gen/config/formal_test.go`（`package config`，`//go:build formal`）：只读校验 `verification/tla/generated/proofs.lock.json`（过 `tools/formallock`）+ 2 个 `t.TempDir()` 变异负控（变异 1：移除 `ResolveSecret` 中 `Mode == "DEV"` 守卫以在 `CLUSTER` 子图触发 `Inv_ClusterNeverUsesDevFallback` 违规；变异 2：移除 `SetVars(RUN)` 的 `!RunScopeDeleted[r]` 墓碑守卫或 `DeleteRunScope` 清 `RunScopePresent[r]` 以触发 `Inv_DeletedRunHasNoActiveVars` 违规；均断言 `err == nil && res.ExitCode != 0`）。
- **严禁触碰的禁区**：
  - 严禁在本片实现真实 AES-GCM 密钥文件读取或 `daprhost` Secret Store 挂载（留给 Stage 4；本片纯域仅定义密文字段与加解密接口边界）；
  - 严禁手改 `internal/actor/gen/config/*.gen.go` 或 `verification/tla/generated/*`；
  - 严禁触碰存量 v1 `internal/provider` 或 `internal/cli`。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/actor/config/domain/state.go` | 根域状态结构、运行模式与哨兵错误定义（`ErrModeUnset`、`ErrRunScopeDeleted` 等） |
| Create | `internal/actor/config/domain/secret.go` | 纯 ASCII 键名校验 `ValidateSecretKey`、加密 Secret 账本操作与双模式 `ResolveSecretDecision` |
| Create | `internal/actor/config/domain/vars.go` | `global < project < run` 三级变量单调敏感合并与 `DeleteRunScope` 墓碑归约 |
| Create | `internal/actor/config/domain/state_test.go` | 覆盖 Secret CRUD、双模式回退边界、三级变量合并与墓碑拒写、`TestConfigDomain_Adversarial` 五探针测试 |
| Create | `contracts/actors/config_spec.go` | `ConfigActor` Dapr Actor 规约、8 个 `//sofa:rpc` 动作、`//tla:model_set`/`//tla:bound` 与 4 条单状态 `Inv_*` |
| Create | `internal/actor/gen/config/domain_iface.gen.go`、`internal/actor/gen/config/config_actor.gen.go` | `tools/specgen` 生成的 Dapr Actor 代码（`package config`，零手改） |
| Create | `internal/actor/gen/config/logic.go` | `package config` 极薄纯适配层，委托 `internal/actor/config/domain`（受 `hookspurity` 守护） |
| Create | `internal/actor/gen/config/actor_test.go` | `package config` 基于 `nib/actorrt.NewMemHarness()`、`StateManager().SimulateDeactivate()` 与 `FailNextSave` 的集成测试 |
| Create | `internal/actor/gen/config/formal_test.go` | `package config` `//go:build formal` 只读 `proofs.lock.json` 校验 + 2 个变异负控测试 |
| Create/Update | `verification/tla/generated/Config.tla`、`Config.cfg`、`proofs.lock.json` | `tools/specgen --tla-out --verify --update-lock` 生成产物（零手改） |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **Tier-1 领域与 `MemHarness` 测试**：覆盖 `ConfigureMode` 一次性冻结（二次调用拒绝）、Secret 合法/非法键名、覆写递增 `Revision`、`DeleteSecret` 幂等、集群模式未登记返回 `ERR_NOT_FOUND`、`--dev` 模式未登记回退 `USE_DEV_ENV_FALLBACK` 且已登记优先 `USE_STORED`、`global < project < run` 合并与严格单调 OR `Sensitive` 掩码投影、`DeleteRunScope` 清理单 Run 并写墓碑（随后再对同 `runID` `SetVars` 返回 `ErrRunScopeDeleted`，且不触及兄弟 Run / `global` / `project`）。
2. **`TestConfigDomain_Adversarial`（5 探针）**：
   - Probe 1：同键在 `global`、`project`、`run` 三层并存时交叉读写与删除，验证底层 `Sensitive=true` 无法被高层 `Sensitive=false` 降级且各层互不污染；
   - Probe 2：两个不同 Run (`r1`, `r2`) 使用相同变量键名，删除 `r1` 不影响 `r2`，重复删除 `r1` 幂等，且后续 `SetVars(r1)` 被墓碑拒绝；
   - Probe 3：通过 `harness.StateManager().SimulateDeactivate()` 构造新 `*MemStateManager` 并实例化全新 `ConfigActor` 重载，断言 `Mode`、Secret 密文、三级变量与 Run 墓碑集完全持久保留；
   - Probe 4：设置 `harness.StateManager().FailNextSave = true` 注入持久化写失败，断言内存中不暴露未提交的新 Secret/变量；
   - Probe 5：边界输入测试（空键名、含换行/等号/数字开头非法键名、UTF-8 变量值、超大 JSON 载荷、外部注入 `UpdatedAtUnix` 与敏感值脱敏断言）。
3. **Tier-3 形式化测试**：`go test -tags=formal -count=1 ./internal/actor/gen/config/...` 验证 `<= 50k` 态、0s 只读锁命中与 2 个负控变异均触发 TLC `err == nil && res.ExitCode != 0`。

---

## 4. 验收门禁

1. `go run ./tools/hookspurity/cmd/hookspurity ./internal/actor/config/... ./internal/actor/gen/config/...` 零告警。
2. `go test -tags=formal -count=1 ./internal/actor/gen/config/...` 正负控全绿。
3. `go run ./scripts/check-go-quality.go --full --all-tla` 全 5 阶段绿灯退出码 `0`。
