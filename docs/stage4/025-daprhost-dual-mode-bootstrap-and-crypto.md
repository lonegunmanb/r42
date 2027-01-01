# 分片 025：双模式 `DaprActorHost` 组件装配、AES-GCM 密钥封装与 `0600 server.token` 引导

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V、VI）与 [docs/architecture-contract.md](../architecture-contract.md)（§1、§2.2、§4）。
> **所属阶段**：Stage 4（Dapr 宿主装配与双模式 `nib` 调度闭环 · 第 1 片）
> **前置依赖**：Stage 0（`001`–`004`）、Stage 1（`006`–`009`）
> **工作量预算**：`C=4 (ModeDev r42 品牌化组件清单渲染与 master-key 复用 / ModeCluster PG v2+Redis secretKeyRef 零明文清单 / AESGCMKeyring 强制 AAD 绑定与轮换 / 跨平台 0600+DACL server.token 原子引导), B=3 (nib/daprhost.EnsureMasterKey + internal/brand.DefaultR42 + Dapr StateStore/PubSub/SecretStore/NameResolution YAML 边界), L=0 (纯新增 internal/controlplane/bootstrap 包，零改写存量 v1 代码), S=3 (单机 nameresolution.sqlite cleanupInterval=0s + state.sqlite vs 集群双 secretKeyRef 校验 / AES-GCM 随机 Nonce 与强制 AAD 防版本替换 / 符号链接与空文件 Fail-Closed 拦截), G=0 (纯 Go 单元测试与五探针对抗测试，零真实 daprd/PG/Redis 进程依赖) => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在新建包 **`internal/controlplane/bootstrap/`** 中构建 `r42 server` 单机 `--dev` 与分布式集群 `--nib-endpoint` 双模式的 `r42` 品牌化 Dapr 组件清单引导器、AES-256-GCM 宿主 Secret 信封加解密器（供分片 `026` `ConfigActor` 注入）以及跨平台受限 `0600 <state-dir>/server.token` 鉴权令牌引导：
  1. **双模式 `r42` 品牌化 Dapr 组件清单渲染（`internal/controlplane/bootstrap/components.go`）**：
     - **为什么本地渲染而非直调 `daprhost.WriteComponentsWithOptions`**：上游 `sofa/nib/daprhost/components.go` 硬编码 `"sofa-secrets"`/`"sofa-statestore"`/`"sofa-pubsub"`/`"sofa-dapr-config"` 且其 `PubSubOptions` 以明文写出 `redisPassword`。本片直接复用 **`daprhost.EnsureMasterKey(cfg.StateDir)`** 生成加密主密钥文件 `master-key.json`，并以 `internal/brand.DefaultR42()` 渲染 `r42` 专属组件清单（`r42-secrets`、`r42-statestore`、`r42-pubsub`、`r42-dapr-config`），**零 `"sofa"` 硬编码**（并记录分片 `030` 约束：装配 `daprhost.Manager` 时须传入预渲染组件目录且禁止覆盖 `r42` 清单）；
     - 冻结公开签名与结构：
       - `Mode`（`ModeDev = "dev"`、`ModeCluster = "cluster"`）
       - `HostConfig{Mode Mode, StateDir string, NameResolutionDBPath string, NibEndpoint string, PostgresConnectionStringRef string, RedisAddr string, RedisPasswordRef string, RedisEnableTLS bool, SecretStoreName string}`（`NameResolutionDBPath` 省略时默认 `filepath.Join(cfg.StateDir, "name-resolution.db")`）
       - `PreparedHost{ComponentsDir string, NameResolutionConfigPath string, MasterKeyPath string, StateStoreName string, PubSubName string, SecretStoreName string}`
       - `PrepareHostComponents(cfg HostConfig) (*PreparedHost, error)`：
         - **`ModeDev`**：调用 `daprhost.EnsureMasterKey(cfg.StateDir)`，渲染 `r42-secrets`（`secretstores.local.file` 指向 `master-key.json`）、`r42-statestore`（`state.sqlite`，含 `actorStateStore: "true"`、`primaryEncryptionKey` 经 `secretKeyRef` 引用 `masterEncryptionKey`、`timeout: "10s"`、`busyTimeout: "5s"`）、`r42-pubsub`（`pubsub.in-memory`）与 `r42-dapr-config`（`nameresolution.sqlite` 显式配置 **`cleanupInterval: "0s"`**）；
         - **`ModeCluster`**：强制校验 `NibEndpoint`、`PostgresConnectionStringRef`、`RedisAddr`、`RedisPasswordRef`、`SecretStoreName` 全部非空（任一缺失或任一 `*_Ref` 疑似含明文连接串如 `postgres://` / `password=` 时 Fail-Closed 报错），渲染 `state.postgresql` v2（`actorStateStore: "true"`，`connectionString` 经 `secretKeyRef` + `auth.secretStore: cfg.SecretStoreName` 引用 `PostgresConnectionStringRef`）与 `pubsub.redis`（`redisPassword` 经 `secretKeyRef` + `auth.secretStore: cfg.SecretStoreName` 引用 `RedisPasswordRef`，按 `RedisEnableTLS` 写 `enableTLS`），**绝不将 PG 或 Redis 明文凭据写入组件 YAML 或错误消息**。
  2. **AES-256-GCM 宿主 Secret 信封加解密器（`internal/controlplane/bootstrap/crypto.go`）**：
     - 冻结公开接口与构造器：
       - `SecretCipher`：`Encrypt(plaintext []byte) (ciphertextB64 string, keyVersion int, err error)` 与 `Decrypt(ciphertextB64 string, keyVersion int) ([]byte, error)`；
       - `LoadMasterKeyFromFile(path string) ([]byte, error)`：解析 `daprhost.EnsureMasterKey` 产出的 JSON 文件 `{"masterEncryptionKey":"<64-lower-hex>"}` 并严格校验解码后为精确 32 字节；
       - `NewAESGCMKeyring(activeVersion int, keys map[int][]byte) (*AESGCMKeyring, error)`：严格校验 `activeVersion > 0`、`activeVersion` 存在于 `keys`、每个 `version > 0` 且密钥精确为 32 字节（深拷贝隔离）；
     - **强制规范化密文与 AAD 绑定**：每次 `Encrypt` 用 `crypto/rand` 生成全新 12 字节 Nonce，**强制绑定规范 AAD `fmt.Sprintf("r42.secret.v1:kv=%d", keyVersion)`**，输出 `base64.StdEncoding` 编码的 `nonce || gcmCiphertextAndTag`；`Decrypt` 校验解码长度 `>= 28` 字节（12B nonce + 16B tag）并以相同 AAD 验签，任意 1 字节或 `keyVersion` 被篡改均认证失败且绝不回显明文。
  3. **跨平台 `0600` + NTFS DACL `<state-dir>/server.token` 原子引导（`token.go`、`token_unix.go`、`token_windows.go`）**：
     - `EnsureServerToken(stateDir string, explicitToken string) (token string, generated bool, err error)`：
       - `explicitToken != ""` 直接返回 `(explicitToken, false, nil)` 不写盘；
       - 读写前统一通过 `os.Lstat` 检查目标路径：**拒绝符号链接与目录**（跨平台防 TOCTOU 替换）；
       - 文件已存在时读取并 `strings.TrimSpace`：若为空串则 **Fail-Closed 报错**（绝不静默覆盖损坏文件），非空则返回 `(existing, false, nil)`；
       - 文件不存在时经 `os.CreateTemp(stateDir, ".r42-token-*.tmp")` 创建临时文件、**写令牌前先施加权限限制**（Unix `0600` 在 `token_unix.go`；Windows 纯 Go `golang.org/x/sys/windows` 当前用户专属受限 DACL 在 `token_windows.go`，满足 `CGO_ENABLED=0`），写入 32 字节随机高熵 64 位小写 hex 令牌、`Sync()` + `Close()` 后原子 `os.Rename` 至 `<state-dir>/server.token` 并复核权限。
- **严禁触碰的禁区**：
  - 严禁在本片拉起真实 `daprd` / `scheduler` / `placement` 进程或注册业务 Actor（留给分片 `030`）；
  - 严禁在生成的任何 YAML 文件或报错中出现 PG/Redis 明文凭据或 `"sofa-"` 硬编码组件名；
  - 严禁导入 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}`（仅允许 `sofa/nib/...`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/controlplane/bootstrap/components.go` | `HostConfig`/`PreparedHost` 与双模式 `r42` 品牌化 Dapr 组件清单渲染（复用 `daprhost.EnsureMasterKey`） |
| Create | `internal/controlplane/bootstrap/crypto.go` | `SecretCipher`、`LoadMasterKeyFromFile` 与强制 AAD 绑定的多版本 `AESGCMKeyring` |
| Create | `internal/controlplane/bootstrap/token.go` | `EnsureServerToken`（`os.Lstat` 禁符号链接/目录、空文件 Fail-Closed 与原子写盘） |
| Create | `internal/controlplane/bootstrap/token_unix.go` | Unix 平台 `0600` 权限施加与复核辅助 |
| Create | `internal/controlplane/bootstrap/token_windows.go` | Windows 纯 Go（`golang.org/x/sys/windows`）当前用户受限 NTFS DACL 施加与复核辅助 |
| Create | `internal/controlplane/bootstrap/bootstrap_test.go` | 覆盖双模式组件生成、AES-GCM 轮换与 AAD 篡改检测、`server.token` 权限与 5 探针对抗测试 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **双模式组件清单与令牌单测（`internal/controlplane/bootstrap/bootstrap_test.go`）**：
   - `ModeDev` 调用 `PrepareHostComponents`：验证 `r42-secrets`、`r42-statestore`（`state.sqlite`、`actorStateStore: "true"`、`primaryEncryptionKey` `secretKeyRef`）、`r42-pubsub`（`pubsub.in-memory`）与 `r42-dapr-config`（`nameresolution.sqlite` `cleanupInterval: "0s"`），且全部文件零 `"sofa-"` 字符串；
   - `ModeCluster`：缺失任一必填项或 `PostgresConnectionStringRef` 传入裸 `postgres://user:pass@...` 时 Fail-Closed 报错；齐全时生成 `state.postgresql` v2 与 `pubsub.redis` 且两者均通过 `secretKeyRef` + `auth.secretStore` 引用凭据；
   - `EnsureServerToken`：显式传入不写盘、首次缺失生成 64 位小写 hex 受限文件、二次调用幂等返回同一令牌、已存在空/纯空白文件 Fail-Closed 报错。
2. **`TestBootstrap_Adversarial`（5 探针）**：
   - Probe 1：对同一明文连续调用两次 `AESGCMKeyring.Encrypt` → 两次密文不同（随机 12B Nonce），均能无损还原原文；`LoadMasterKeyFromFile` 正确解析 `EnsureMasterKey` 产出的 `master-key.json`；
   - Probe 2：翻转密文任意 1 字节、截断至 `< 28` 字节、或传入错误 `keyVersion`（触发 AAD 不匹配）→ `Decrypt` 均返回认证失败错误；
   - Probe 3：主密钥轮换（v1 加密密文，升级 `ActiveVersion = 2` 后新增 v2 密文）→ v1 与 v2 密文均可解密，且新密文标记 `keyVersion = 2`；
   - Probe 4：`<state-dir>/server.token` 为目录或符号链接（Windows 无特权创建 symlink 时跳过 symlink 子项但保留目录/只读权限断言，Unix 必跑 symlink）→ `EnsureServerToken` 拒绝读取与覆盖；
   - Probe 5：`ModeCluster` 全量 YAML 与报错断言**绝不包含**任何 PG 或 Redis 明文密码，且 `goleak` 零泄漏。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/controlplane/bootstrap/...` 全绿且 `goleak` 零泄漏。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
