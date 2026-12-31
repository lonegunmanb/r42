# 分片 014：自包含 `.r42plan` v2 归档、零明文护栏与三级变量 `fork` 合并

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V）与 [docs/hcl-contract.md](../hcl-contract.md)（§1）。
> **所属阶段**：Stage 2（HCL v2、插件锁文件、自包含 `.r42plan` 与非阻塞求值 · 第 6 片）
> **前置依赖**：分片 `011c`、`013`
> **工作量预算**：`C=3 (自包含 .r42plan v2 确定性 tar.gz 归档打包与校验解包 / VerifyHarnessLocks 锁校验与无环零明文 Secret 守卫 / 三级变量与 fork 合并及脱敏预览纯函数), B=2 (internal/plan v1-v2 兼容边界 + nib/harness CanSatisfyHarnessLockWithOptions 边界), L=1 (internal/plan 709 LOC 属 500-1500 区间), S=3 (Load 2 字节魔数分发与有界解压防炸弹 / SHA-256 篡改、重复条目与路径穿越拦截 / 递归大小写无关 *.r42vars 排除与明文凭据拒绝), G=0 (纯 Go 单元测试，零外部服务依赖) => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：将 `.r42plan` 升级为离线自包含的 v2 确定性归档格式（供客户端 `r42 apply` 上传至 `r42 server` 离线还原全部配置/Prompt/脚本资产，同时 100% 兼容读取旧版 v1 裸 JSON `.r42plan`），并在打包期强制执行插件锁校验、`*.r42vars` 排除与零明文密钥护栏：
  1. **确定性自包含 `.r42plan` v2 归档（`internal/plan/archive.go`）**：
     - **依赖方向不变量**：`internal/plan` 调用 `internal/harness.VerifyHarnessLocks`，因此**严禁 `internal/harness` 反向导入 `internal/plan`**；
     - **冻结公开契约**：
       - `ArchiveOptions{BundleDir string, StateDir string, RemoteHarnesses []harness.Spec, LockOpts nibharness.LockOptions, AllowLegacyPlaintextSecrets bool}`（`BundleDir` 为空时默认取 `planned.Directory()`）；
       - `ArchiveManifest{FormatVersion int, PlanSHA256 string, BundleSHA256 string, PluginsLockSHA256 string, HasPluginsLock bool}`（`FormatVersion == 2`）；
       - `LoadedArchive{Plan *Plan, Manifest ArchiveManifest, PluginsLockRaw []byte}`（内部持有经 SHA-256 全量校验的内存 `bundleEntries`，调用 `ExtractBundle(dstDir string) error` 直接落盘已校验内存副本，彻底消除验签与解包之间的 TOCTOU 窗口）；
     - **归档布局与确定性规则**（gzip 头部零时间戳、tar 按 POSIX 相对路径字典序、`ModTime = 0`、`Uid/Gid = 0`、权限归一化 `0644`/`0755`）：
       - `manifest.json`；
       - `plan.json`（冻结的 `Marshal(planned)` 输出）；
       - `plugins.lock.json`（磁盘上的 `.r42/plugins.lock.json` 在归档内规范化为顶层 `plugins.lock.json`，因 `.r42/` 目录整体排除于 `bundle/` 之外；当 `RemoteHarnesses` 非空时先调用 `harness.VerifyHarnessLocks` 校验通过后封装）；
       - `bundle/...`：递归收集静态资产，**在所有目录深度且大小写无关**地排除 `*.r42vars`、`*.auto.r42vars`、`.r42/`、`.git/`、`.env` / `.env.*` 以及所有符号链接（防止 Windows NTFS 上 `.ENV` 或 `Secrets.R42VARS` 泄漏）；`BundleSHA256` 按排序后的 `(relPath, perm, content)` 确定性计算；
     - **写盘、2 字节魔数分发与解包安全护栏（`internal/plan/file.go`、`archive.go`）**：
       - `SaveArchive` 采用原子落盘（同目录临时文件 + `restrictPlanFile` `0600` + `os.Rename`）；
       - `Load(path)` 先打开文件仅 `Peek` 前 **2 字节**：命中 gzip 魔数 `0x1f 0x8b` 转发 `LoadArchive(path)`（不先调用无界 `os.ReadFile`），否则回退既有 v1 `Unmarshal`（兼容带前导空白或 UTF-8 BOM 的合法 JSON）；
       - `LoadArchive` 同时对压缩输入流与**全部 tar 条目累计解压字节数**施加 `io.LimitReader` 上限（`MaxArchiveBytes = 256 MiB`、`MaxSingleFileBytes = 64 MiB`、`MaxEntries = 10000`）；严格拒绝重复 tar 路径（防条目遮蔽）、`{manifest.json, plan.json, plugins.lock.json, bundle/...}` 以外的顶层条目、`HasPluginsLock` 与实际存在性不一致、符号链接/硬链接、绝对路径与 `..` 路径穿越，并先验全量 SHA-256。
  2. **无环零明文密钥守卫与插件锁校验（`internal/plan/secret_guard.go`、`internal/harness/lock.go`）**：
     - 在 `internal/harness/lock.go` 补齐分片 `013` 延后的 `VerifyHarnessLocks(stateDir string, specs []Spec, opts nibharness.LockOptions) error`（复用 `ReadLockFileWithOptions` + `CanSatisfyHarnessLockWithOptions`），由 `SaveArchive` 直接调用；
     - **`internal/plan/secret_guard.go` 严禁导入 `internal/module/spec` 或 `internal/research/spec`**（二者已依赖 `internal/plan`，防 Go 循环依赖）：`ValidateZeroPlaintextSecrets(planned *Plan) error`（`planned == nil` 返回校验错误）递归遍历 `planned.Nodes()` 与嵌套 `node.Module.Plan`，对 `NodeSpec.Config` 先执行 `UnmarkDeep()`（防止对敏感标记的 `cty.Value` 调用 `AsString()` 触发 `go-cty` panic）再做无模式 `cty.Value` 与 `payload` 原始 `encoding/json` 递归键值扫描，拒绝非空明文凭据键（`api_key`、`bearer_token`、`access_key`、`access_key_id`、`secret_key`、`secret_access_key`），报错仅指出节点地址与字段名，**严禁在错误信息中回显任何明文值**。
  3. **三级输入变量与 `fork` 合并纯函数（`internal/plan/vars.go`）**：
     - 冻结 `VarValue{ValueJSON string, Sensitive bool}`；
     - `MergeTieredVars(global, project, run, cliOverrides map[string]VarValue) map[string]VarValue`：按 `global < project < run < cliOverrides` 优先级合并，遵循与分片 `006` `ConfigActor` 一致的**单调 OR `Sensitive` 传播**；
     - `BuildForkVarSet(baseRunVars, forkOverrides map[string]VarValue) map[string]VarValue` 与 `RedactVarPreview(vars map[string]VarValue) map[string]string`（敏感键统一渲染为 `"<sensitive>"`，非敏感键保留原始 `ValueJSON`）。
- **严禁触碰的禁区**：
  - 严禁将 `*.r42vars` / `*.auto.r42vars` 或解析后的 Secret 明文写入 `.r42plan` 归档；
  - 严禁在 `internal/plan` 中导入 `internal/module/spec` 或 `internal/research/spec`；
  - 严禁在本片修改 `cmd/r42` CLI 参数或实现服务端上传接口（留给 Stage 4）；
  - 严禁破坏既有 `internal/plan` `Save`/`Load` 全部 v1 单元测试。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `internal/harness/lock.go` | 新增 `VerifyHarnessLocks`（复用 `ReadLockFileWithOptions` 与 `CanSatisfyHarnessLockWithOptions`） |
| Modify | `internal/harness/lock_test.go` | 补充 `VerifyHarnessLocks` 缺失锁、版本漂移、篡改摘要与签名降级 Fail-Closed 单测 |
| Create | `internal/plan/archive.go` | `ArchiveOptions`/`ArchiveManifest`/`LoadedArchive` 与确定性 `tar.gz` 原子打包/有界验签解包 |
| Create | `internal/plan/secret_guard.go` | 无环 `ValidateZeroPlaintextSecrets`（`UnmarkDeep` + 原始 JSON 递归明文凭据拦截，零明文回显） |
| Create | `internal/plan/vars.go` | `VarValue`、`MergeTieredVars`、`BuildForkVarSet` 与 `RedactVarPreview` 纯函数 |
| Modify | `internal/plan/file.go` | `Load(path)` 按 2 字节 gzip 魔数无界免读分发 v2 归档与 v1 裸 JSON |
| Create | `internal/plan/archive_test.go` | 归档确定性、SHA-256 篡改、重复条目/路径穿越/解压炸弹与递归大小写无关排除测试 |
| Create | `internal/plan/secret_guard_test.go` | 覆盖敏感标记 `cty.Value` 无 panic、嵌套子模块明文 `api_key`/`secret_access_key` 拦截与零回显测试 |
| Create | `internal/plan/vars_test.go` | 覆盖三级变量合并、`BuildForkVarSet`、单调 OR `Sensitive` 传播与 `RedactVarPreview` 单测 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **归档确定性与安全 5 探针（`internal/plan/archive_test.go`）**：
   - 相同输入连续两次 `SaveArchive` 输出字节级完全一致；`Load(path)` 无损加载 v2 归档与含前导空白/BOM 的 v1 裸 JSON；
   - Probe 1：篡改归档内 `plan.json`、`plugins.lock.json` 或 `bundle/` 任意 1 字节，或 `HasPluginsLock` 与条目不符 → `LoadArchive` 立即拒收；
   - Probe 2：构造含重复 `plan.json` 条目、未知顶层条目、`../escape.txt`、绝对路径或符号链接的恶意 `tar.gz` → 零落盘直接报错；
   - Probe 3：构造解压后超 `MaxArchiveBytes` / `MaxSingleFileBytes` / `MaxEntries` 的 gzip 压缩炸弹 → 有界拦截不 OOM；
   - Probe 4：子目录中放入 `Secrets.R42VARS`、`.ENV`、`.r42/tmp` 与符号链接 → 全部递归大小写无关排除；
   - Probe 5：含远端 `harness` 时校验并封装 `plugins.lock.json`；锁缺失或版本漂移时 `SaveArchive` Fail-Closed 报错且不留半截目标文件。
2. **零明文守卫与变量合并测试（`secret_guard_test.go`、`vars_test.go`）**：
   - `ValidateZeroPlaintextSecrets(nil)` 返回错误；嵌套子模块含敏感标记 `cty.Value` 与明文 `api_key = "sk-secret-123"` / `secret_access_key` 时无 panic 拦截且错误消息**绝不包含**明文值；
   - `MergeTieredVars`、`BuildForkVarSet` 与 `RedactVarPreview` 验证底层 `Sensitive=true` 不可被高层降级且脱敏输出 `"<sensitive>"`（并确保全部导出符号被单测调用以通过 `deadcode -test`）。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/plan/... ./internal/harness/...` 全绿。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`（零 `deadcode` 告警、零循环依赖）。
