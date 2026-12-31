# 分片 013：`r42 init` 远端 Harness 插件验签与多平台 `.r42/plugins.lock.json`

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V）与 [docs/hcl-contract.md](../hcl-contract.md)（§1、§2.2）。
> **所属阶段**：Stage 2（HCL v2、插件锁文件、自包含 `.r42plan` 与非阻塞求值 · 第 5 片）
> **前置依赖**：分片 `011a`
> **工作量预算**：`C=3 (internal/harness/lock.go 适配器与静态 harness 扫描 / 远端插件验签与 .r42/plugins.lock.json 原子同步 / internal/project/project.go init 事务接入), B=1 (直接复用 github.com/lonegunmanb/sofa/nib/harness 锁文件与验签原语，零重复造轮子), L=1 (internal/project 575 LOC 属 500-1500 区间 + internal/harness 纯新增), S=3 (缓存条目复用 vs --upgrade 强制刷新 / 验签失败事务回滚不留脏锁文件 / 无远端 harness 时清理陈旧锁文件与畸形锁处理), G=0 (纯 Go 单元测试，注入假 ReleaseFetcher/AttestationVerifier，零公网依赖) => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：直接复用上游 `github.com/lonegunmanb/sofa/nib/harness`（`lock.go`）与 `nib/harness/spec`，为 `r42 init` 接入 `harness "<name>"` 远端插件多平台 SHA-256 验签与 `.r42/plugins.lock.json` 原子落盘（Plan 期 `VerifyHarnessLocks` 校验留在真实调用方所在的分片 `014`，确保本片零 `deadcode` 告警）：
  1. **`r42` → `nib/harness` 薄适配与静态扫描（`internal/harness/lock.go`）**：
     - `ToNibHarnessConfig(spec Spec) (harnessspec.HarnessConfig, error)`：映射 `Name`/`Source`/`Version`/`Signature`/`SigningKey`/`EnvRefs`，并**必须调用 `cfg.Validate()`** 以填充 `SourceHost`/`SourceOwner`/`SourceRepo` 并归一化默认 `Signature`（`"" -> SignatureModeAuto`）；
     - `ScanRemoteHarnesses(ctx context.Context, configDir string) ([]Spec, error)`：通过 `internal/config.LoadDirectoryContext` 扫描 `*.r42.hcl` 中的顶层 `harness "<name>"` 块，**必须检查 `diags.HasErrors()`**、拒绝跨文件重复的 `harness "<name>"` 名称；以 `nil` `EvalContext` 静态求值全部 4 个锁相关属性（`source`、`version`、`signature`、`signing_key`，任一含非常量表达式即报错）；忽略 `LocalDiscovery == true`（`source` 与 `version` 均省略）的本机发现块，仅提取远端块并按块名字典序排序；
  2. **多平台验签与 `.r42/plugins.lock.json` 同步（`internal/harness/lock.go`）**：
     - `SyncPluginLockFile(ctx context.Context, configDir, stateDir string, opts nibharness.LockOptions) (nibharness.PluginLockFile, bool, error)`：
       - 若 `ScanRemoteHarnesses` 返回空集（纯 v1 零声明或全部为本机发现块）：若 `stateDir/plugins.lock.json` 已存在则安全删除陈旧锁文件，返回 `(empty, false, nil)`（绝不向纯 v1 项目写出空壳锁文件）；
       - 若存在远端插件：
         - 构造缺省依赖（**严禁传 `nil` 以防空指针解引用**）：`opts.ReleaseFetcher == nil` 时默认 `nibharness.NewDefaultReleaseFetcher()`，`opts.AttestationVerifier == nil` 时默认 `nibharness.NewDefaultAttestationVerifier()`，`lookupEnv` 默认 `os.LookupEnv`；
         - 调用 `nibharness.ReadLockFileWithOptions(stateDir, opts)` 读取既有锁文件：若返回 `os.ErrNotExist` 视为空缓存继续；若既有锁文件损坏，当 `opts.Upgrade == true` 时允许忽略损坏旧锁并重建，当 `opts.Upgrade == false` 时 Fail-Closed 报错；
         - 将 `existing.Plugins` 按 `entry.Name` 索引为 `map[string]nibharness.PluginLockEntry`：对每个远端插件，若 `!opts.Upgrade` 且 `nibharness.CanReuseCachedEntryWithOptions(cfg, entry, opts)` 为真，通过 `nibharness.CloneLockEntry(entry)` 直接复用缓存（零网络请求）；否则调用 6 参数 `nibharness.ResolveAndVerifyPluginWithOptions(ctx, cfg, fetcher, verifier, lookupEnv, opts)` 完成验签与全平台 SHA-256 收集；
         - 全部验证通过后组装 `nibharness.PluginLockFile{FormatVersion: nibharness.LockFormatVersion, Plugins: entries}`，经 `nibharness.WriteLockFile(filepath.Join(stateDir, nibharness.LockFileName), lockFile)` 原子落盘至 `.r42/plugins.lock.json`。
  3. **`project.Init` 事务集成（`internal/project/project.go`）**：
     - 在 `project.InitOptions` 仅追加可选字段 `PluginLockOpts nibharness.LockOptions`（单测可注入假 `ReleaseFetcher` 与 `AttestationVerifier`）；
     - 在 `project.Init` 事务窗口内，于 `module.Init(...)` 之后、**`activateConfiguration(staging, ...)` 与 `writeState(...)` 之前**调用 `harness.SyncPluginLockFile(ctx, staging, state, lockOpts)`（其中 `lockOpts.Upgrade = options.PluginLockOpts.Upgrade || options.Upgrade || sourceChanged || interrupted`，与 `module.Init` 刷新策略一致）：
       - 若验签失败，遵循 `project.go:74-78` 既有事务策略：当 `!interrupted` 时清理 `.initializing`（已中断的事务保留 `.initializing` 标记）并立即返回错误，确保绝不提前写出 `.r42/config/.initialized.json` 或半截 `.r42/plugins.lock.json`。
- **严禁触碰的禁区**：
  - 严禁重新实现 GitHub Release 下载、PGP 验签、OIDC Attestation 校验或 `plugins.lock.json` JSON 编解码（100% 委托 `github.com/lonegunmanb/sofa/nib/harness`）；
  - 严禁在本片提前编写无生产调用方的 `VerifyHarnessLocks`（留给分片 `014` 随 `.r42plan` 打包一并落地，保持零 `deadcode-allowlist.txt`）；
  - 严禁在本片实现执行期插件下载解压（`nib/harness/installer.Installer.Prepare` 留给 Stage 3 分片 `018`）；
  - 严禁发起任何真实公网请求（全部单元测试使用内存假 `ReleaseFetcher`/`AttestationVerifier`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/harness/lock.go` | `ToNibHarnessConfig`（含 `cfg.Validate()`）、`ScanRemoteHarnesses` 与 `SyncPluginLockFile` 薄适配 |
| Create | `internal/harness/lock_test.go` | 覆盖多平台锁定、缓存命中 vs `Upgrade`、损坏锁文件处理、PGP/Attestation 失败与陈旧锁清理单测 |
| Modify | `internal/project/project.go` | `InitOptions` 追加 `PluginLockOpts`，在 `module.Init` 后、`activateConfiguration` 前调用 `harness.SyncPluginLockFile` |
| Modify | `internal/project/project_test.go` | 补充 `project.Init` 远端插件锁文件落盘、纯 v1 零声明无锁文件与验签失败事务回滚回归测试 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **`internal/harness/lock_test.go`（零网络，全内存注入 `ReleaseFetcher` / `AttestationVerifier`）**：
   - 纯 v1 零 `harness` 声明与纯本机发现 `harness`：跳过网络请求，不生成 `plugins.lock.json`；若目录已有陈旧 `plugins.lock.json` 则自动清理；
   - 远端 `harness` 首次 `SyncPluginLockFile`：验证 `cfg.Validate()` 填充 `SourceHost`/`SourceOwner`/`SourceRepo`、`checksums.txt` 解析、`attestation` 与 `pgp` 验签成功并写出 `format_version == 1` 且确定性排序的 `plugins.lock.json`；
   - 缓存复用 vs `Upgrade: true`：二次调用且 `Upgrade: false` 时 `ReleaseFetcher` 调用次数为 `0`；`Upgrade: true` 时重新拉取并刷新摘要；损坏的既有 `plugins.lock.json` 在 `Upgrade: false` 报错、在 `Upgrade: true` 正常重建；
   - 边界与错误处理：HCL 语法错误（`diags.HasErrors()`）、跨文件重复 `harness "<name>"`、`source`/`version`/`signature`/`signing_key` 含非常量表达式均报错；同文件多个远端 `harness` 其中一个验签失败时绝不写出部分成功的 `plugins.lock.json`。
2. **`internal/project/project_test.go` 事务回归**：
   - `project.Init` 成功初始化含远端 `harness` 的项目后，`.r42/plugins.lock.json` 与 `.r42/config/.initialized.json` 同时存在且 `.initializing` 事务标记已清除；
   - `project.Init` 在插件验签失败时返回错误，且 `.r42/config/.initialized.json` 与 `.r42/plugins.lock.json` 均未写入。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/harness/... ./internal/project/...` 全绿且零真实网络依赖。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`（零 `deadcode` 告警、零 `deadcode-allowlist.txt` 新增）。
