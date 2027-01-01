# 分片 026：`ConfigActor("global")` 宿主装配、信封加解密门面与双模式 Secret 介导

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V）与 [docs/architecture-contract.md](../architecture-contract.md)（§2.1、§2.2）。
> **所属阶段**：Stage 4（Dapr 宿主装配与双模式 `nib` 调度闭环 · 第 2 片）
> **前置依赖**：Stage 1（`006`）、Stage 4（`025`）
> **工作量预算**：`C=3 (ConfigActor 追加只读 GetMode RPC 并重生成 / SecretService 门面封装 AES-GCM 加解密、KeyVersion 规范编解码与双模式解析 / TieredVarsService 单项写、合并查询与 DeleteRunScope), B=3 (internal/actor/gen/config Actor 边界 + internal/controlplane/bootstrap.SecretCipher + nib/redact 边界), L=0 (纯新增 internal/controlplane/configsvc 包 + contracts/actors/config_spec.go 最小追加 1 条只读查询), S=3 (单机 DEV 回退 envLookup vs 集群 CLUSTER 绝不读宿主机 env 双重 Fail-Closed / 重启 GetMode 校验防 DEV-CLUSTER 混用状态库 / 规范 v<N> KeyVersion 校验与白名单 BuildEnvLookup), G=2 (tools/specgen 重生成 ConfigActor + proofs.lock.json + hookspurity + formal 测试) => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在新建包 **`internal/controlplane/configsvc/`** 中完成 Stage 1 `ConfigActor("global")` 与分片 `025` `bootstrap.SecretCipher`（`AESGCMKeyring`）的宿主装配与业务门面，为分片 `028`（`RunActor` 调度）与 Stage 5（REST/CLI `r42 secret`）提供零明文落盘的统一配置/密钥介导层：
  1. **补齐 `ConfigActor` 只读 `GetMode` 查询（`contracts/actors/config_spec.go`、`internal/actor/gen/config/logic.go`）**：
     - 在 `contracts/actors/config_spec.go` 追加第 9 个只读 RPC `OnGetMode`（`//sofa:rpc method=GetMode readonly=true req=GetModeRequest resp=*GetModeResp`，返回当前持久化的 `Mode string`），经 `go run ./tools/specgen/cmd/specgen --spec contracts/actors/config_spec.go --go-out internal/actor/gen/config --tla-out verification/tla/generated --verify --update-lock` 重生成（**零手改 `*.gen.go` 与 `Config.tla`**），使重启后可无副作用读取已冻结模式。
  2. **Actor 门面构造与启动模式一致性校验（`internal/controlplane/configsvc/service.go`）**：
     - 定义 9-RPC 薄接口 `ConfigActorClient`（进程内 `*config.ConfigActor` 直接天然满足，零额外适配；远端 Dapr Proxy 客户端留给分片 `030`）；
     - 冻结哨兵错误与枚举：`ErrModeConflict`、`ErrSecretNotFound`、`ResolveSource`（`SourceStored`、`SourceDevEnvFallback`），并直接透传 `domain.ErrRunScopeDeleted`；
     - `NewService(actor ConfigActorClient, cipher bootstrap.SecretCipher, mode bootstrap.Mode, envLookup func(string) (string, bool), nowFn func() time.Time) (*Service, error)`：
       - `actor == nil`、`cipher == nil` 或非法 `mode`（非 `bootstrap.ModeDev`/`ModeCluster`）直接报错；
       - `mode` 确定性映射为 `domain.ModeDev` (`"DEV"`) / `domain.ModeCluster` (`"CLUSTER"`)；`nowFn == nil` 默认 `time.Now`；`envLookup == nil` 在 `ModeCluster` 允许、在 `ModeDev` 默认 `os.LookupEnv`；
     - `Init(ctx)`：先调用 `actor.GetMode`——若为 `"UNSET"` 则调用 `actor.ConfigureMode` 冻结当前模式；若已冻结且与当前模式一致则幂等成功；**若已冻结模式与当前启动模式冲突（如 `DEV` 状态库以 `CLUSTER` 启动）则返回 `ErrModeConflict` Fail-Closed 拒绝启动**。
  3. **加密 Secret 门面、规范 `KeyVersion` 编解码与双模式介导（`internal/controlplane/configsvc/secrets.go`）**：
     - **规范 `KeyVersion` 编解码（弥合 `SecretCipher int` 与 `ConfigActor string`）**：统一采用 `"v<N>"` 格式（如 `"v1"`、`"v2"`，要求 `N >= 1` 且无前导零/空白）；`ResolveSecret` 遇到畸形或 `<= 0` 的 `KeyVersion` 字符串立即 Fail-Closed 报错；
     - `SetSecret(ctx, key, plaintext)`：校验 `domain.ValidateSecretKey(key)`，在门面内调用 `cipher.Encrypt([]byte(plaintext))` 得到 `(ciphertextB64, kv)`，仅将密文、`formatKeyVersion(kv)` 与 `nowFn().Unix()` 提交 `ConfigActor.SetSecret`（**`ConfigActor` 永不接触明文**）；
     - `DeleteSecret(ctx, key)` 与 `ListSecrets(ctx)`：`ListSecrets` 仅返回 `[]SecretMetadata{Key, KeyVersion, Revision, UpdatedAtUnix}`（零密文、零明文）；
     - `ResolveSecret(ctx, key) (value string, source ResolveSource, err error)`：
       - **`ModeCluster` 双重 Fail-Closed**：**绝不调用 `envLookup`**，传 `EnvFallbackPresent: false`；仅 `USE_STORED` 时解析 `KeyVersion` 并调用 `cipher.Decrypt`，否则返回 `ErrSecretNotFound`；
       - **`ModeDev` 受控回退**：调用 `envLookup(key)` 并将 `EnvFallbackPresent` 传入 `ConfigActor.ResolveSecret`；`USE_STORED` 优先返回解密托管值，`USE_DEV_ENV_FALLBACK` 返回 `envLookup` 值，否则返回 `ErrSecretNotFound`；
     - `BuildEnvLookup(ctx, allowedRefs []string) (func(string) (string, bool), error)`：对 `allowedRefs` 去重并校验每个 key 合法性（空或非法 key 立即报错）；对白名单内每个 key 调用 `ResolveSecret`——`ErrSecretNotFound` 跳过（返回闭包对该 key 返回 `("", false)`），解密或 Actor 错误立即经 `nib/redact` 脱敏返回。
  4. **三级输入变量门面（`internal/controlplane/configsvc/vars.go`）**：
     - `SetVar(ctx, scope, runID, entry)`（与 `ConfigActor.SetVars` 单项原子 RPC 1:1 对齐，杜绝批量部分失败）；
     - `ResolveVars(ctx, runID)` 与 `RedactVarPreview(entries map[string]domain.VarEntry) map[string]string`（敏感键统一使用 `domain.MaskedValue` 即 `"***"` 脱敏）；
     - `DeleteRunScope(ctx, runID)`（清理并墓碑化，重用已删 `runID` 返回 `domain.ErrRunScopeDeleted`）。
- **严禁触碰的禁区**：
  - 严禁手改 `internal/actor/gen/config/*.gen.go` 或 `verification/tla/generated/Config.{tla,cfg}`（必须由 `tools/specgen` 生成）；
  - 严禁在 `ModeCluster` 下以任何路径调用 `envLookup` 或读取宿主机环境变量；
  - 严禁在本片实现远端 Dapr Proxy、HTTP REST Handler（Stage 5）或启动 `daprd`（分片 `030`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `contracts/actors/config_spec.go` | 追加只读 `OnGetMode` RPC（`GetModeRequest` → `*GetModeResp`） |
| Modify | `internal/actor/gen/config/domain_iface.gen.go` | `tools/specgen` 重生成只读 `QueryGetMode` 接口（零手改） |
| Modify | `internal/actor/gen/config/config_actor.gen.go` | `tools/specgen` 重生成 `GetMode` RPC 方法（零手改） |
| Modify | `internal/actor/gen/config/logic.go` | 实现纯只读 `QueryGetMode` 返回 `ctrl.Mode`（过 `hookspurity`） |
| Modify | `verification/tla/generated/Config.tla`、`Config.cfg`、`proofs.lock.json` | `tools/specgen --verify --update-lock` 更新产物（零手改） |
| Create | `internal/controlplane/configsvc/service.go` | `ConfigActorClient`（9 RPC）、`NewService` 校验与基于 `GetMode` 的幂等/冲突 `Init` |
| Create | `internal/controlplane/configsvc/secrets.go` | `v<N>` 规范编解码、双模式 `ResolveSecret` 与白名单 `BuildEnvLookup` |
| Create | `internal/controlplane/configsvc/vars.go` | `SetVar`、`ResolveVars`、`RedactVarPreview` 与 `DeleteRunScope` 门面 |
| Create | `internal/controlplane/configsvc/service_test.go` | 基于 `MemHarness` 覆盖双模式解析、主密钥轮换、持久化零明文与 5 探针对抗测试 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **核心集成单测（`internal/controlplane/configsvc/service_test.go`，挂载真实 `*config.ConfigActor` + `MemHarness`）**：
   - `SetSecret` 后检查 `MemStateManager` 持久化字节（及 spy `SetSecretRequest`）**零明文残留**，`ListSecrets` JSON 不含明文与密文，`ResolveSecret` 解密还原；
   - `ModeDev` 未登记 key 回退 `envLookup` 返回 `SourceDevEnvFallback`，登记后优先返回 `SourceStored`；
   - `ModeCluster` 注入同名环境变量时断言 `envLookup` 调用次数为 `0` 且返回 `ErrSecretNotFound`；
   - `SetVar` / `ResolveVars` / `RedactVarPreview`（敏感键渲染 `"***"`）与 `DeleteRunScope` 墓碑拒写 `domain.ErrRunScopeDeleted`。
2. **`TestConfigService_Adversarial`（5 探针）**：
   - Probe 1：`ModeDev` `Init` 后经 `SimulateDeactivate()` 重建 Actor，再次以 `ModeDev` `Init` 幂等成功；改以 `ModeCluster` `Init` → 返回 `ErrModeConflict`；
   - Probe 2：主密钥从 `v1` 轮换至 `v2` 后旧 `v1` Secret 可解密、新写使用 `"v2"`；向存储注入畸形 `KeyVersion`（如 `"0"`、`"abc"`）→ Fail-Closed 报错；
   - Probe 3：篡改 `MemStateManager` 中持久化的 `CiphertextB64` 1 字节 → `ResolveSecret` 认证失败且错误信息零明文；
   - Probe 4：`BuildEnvLookup` 白名单隔离（未授权已存 Secret 返回 `("", false)`）、缺失 key 返回 `("", false)`、畸形 key 报错、解密失败报错经 `nib/redact` 零明文；
   - Probe 5：并发多 goroutine 交替 `SetSecret`/`ResolveSecret`/`ResolveVars` → `-race` 零数据竞争且 `goleak` 零泄漏。

---

## 4. 验收门禁

1. `go run ./tools/hookspurity/cmd/hookspurity ./internal/actor/config/... ./internal/actor/gen/config/...` 零告警，且 `go test -tags=formal -count=1 ./internal/actor/gen/config/...` 正负控全绿。
2. `go test -race -count=1 ./internal/controlplane/configsvc/...`（CGO 可用时带 `-race`）全绿且 `goleak` 零泄漏。
3. `go run ./scripts/check-go-quality.go --full --all-tla` 全绿退出码 `0`。
