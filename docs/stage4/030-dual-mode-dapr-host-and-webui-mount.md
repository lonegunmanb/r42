# 分片 030：双模式 `DaprActorHost` 装配、远端 Actor Proxy 与单机 `nib/webui` 挂载

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V、VI）与 [docs/architecture-contract.md](../architecture-contract.md)（§1、§2.1、§2.2、§4）。
> **所属阶段**：Stage 4（Dapr 宿主装配与双模式 `nib` 调度闭环 · 第 6 片）
> **前置依赖**：Stage 1（`006`–`009`）、Stage 3（`017`）、Stage 4（`025`–`029`）
> **工作量预算**：`C=4 (四大 r42 Actor 远端 Dapr Proxy 客户端 / RegisterR42Actors 宿主工厂双钩子绑定与 r42-pubsub 订阅 / 非覆写式 SidecarSupervisor 进程托管 / 双模式 ControlPlaneHost 装配、nib/webui 挂载与有序停机), B=4 (dapr/go-sdk client+service/common + nib/server+nib/webui+nib/blob + nib/daprhost.NewActorStateManager + internal/controlplane/{bootstrap,configsvc,journalsvc,operatorsvc,relaybus,runsvc}), L=0 (纯新增 internal/controlplane/host 包，零存量业务包改写), S=3 (ModeDev 单宿主共置 r42+nib+webui vs ModeCluster 纯远端与 SecretStore 主密钥加载 / 启动失败全量回滚与有序停机零 goleak / Dapr Proxy 双包装保留 actorrt.ErrGuardRejected 与底层错误链), G=0 (Tier-1 可注入 SidecarSupervisor 与进程内 common.Service 确定性测试，真实 daprd 与 SIGKILL E2E 归属分片 031) => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在新建包 **`internal/controlplane/host/`** 中将分片 `025`–`029` 的全部控制面组件收口装配为统一的双模式 `ControlPlaneHost`——支持单机 **`--dev`** 单 `DaprActorHost` 共置 `r42` 4 Actor + 嵌入式 `nib` 3 Actor + `nib/webui` + 本地 `BlobStore`，以及分布式集群 **`--nib-endpoint`** 纯远端 `r42` 控制面模式：
  1. **四大 `r42` Actor 远端 Dapr Proxy 客户端（`internal/controlplane/host/dapr_proxy.go`）**：
     - 定义最小调用接口 `DaprInvoker{InvokeActor(ctx context.Context, in *daprclient.InvokeActorRequest) (*daprclient.InvokeActorResponse, error)}`、`DaprClientProvider func() daprclient.Client`、`DaprInvokerProvider func() DaprInvoker`，以及防 typed-nil 陷阱的 `InvokerProviderFromClient(p DaprClientProvider) DaprInvokerProvider`（内部显式判 `c := p(); if c == nil { return nil }; return c`）；
     - 4 个 Proxy 构造器统一接收 `DaprInvokerProvider` 并静态断言满足各服务层接口：
       - `DaprConfigActorClient`（满足 `configsvc.ConfigActorClient` 9-RPC，`ActorType = "ConfigActor"`, `ActorID = "global"`）；
       - `DaprOperatorActorClient`（满足 `operatorsvc.OperatorActorClient` 9-RPC，`ActorType = "OperatorActor"`, `ActorID = "global"`）；
       - `DaprEventJournalClient`（满足 `journalsvc.EventJournalClient` 5-RPC，`ActorType = "EventJournalActor"`, `ActorID = "global"`）；
       - `DaprRunActorClient`（满足 `runsvc.RunActorClient` 10-RPC，`ActorType = "RunActor"`, `ActorID = runID`，经 `ForRun(runID string)` 工厂创建）；
     - 同步提供 `DaprActorInvoker`（满足 `relay.ActorInvoker`）与 `DaprEventPublisher`（满足 `relay.EventPublisher`）；
     - **语义保真错误解码**：统一经 JSON 编解码请求与响应；当 Dapr 远端返回错误消息包含 `actorrt.ErrGuardRejected.Error()` 时，使用 Go 1.20+ 双包装 `fmt.Errorf("%w: %w", actorrt.ErrGuardRejected, err)`，同时保留 `errors.Is(err, actorrt.ErrGuardRejected)` 与底层传输错误链。
  2. **`r42` 四大 Actor 注册、双钩子状态管理器与 `r42-pubsub` 订阅（`internal/controlplane/host/actor_registry.go`）**：
     - `R42ActorHostConfig{ClientProvider DaprClientProvider, PubSubName string, RelayOptions []relay.RelayBusOption}`（`PubSubName` 缺省取 `brand.DefaultR42().PubSubName` 即 `"r42-pubsub"`）；
     - `RegisterR42Actors(svc common.Service, cfg R42ActorHostConfig) (*relaybus.R42DaprRelayBus, error)` 严格按以下三步执行：
       1. **先装配 `R42DaprRelayBus`（对接分片 `027` 结算与分类器）**：构造 `invProvider := InvokerProviderFromClient(cfg.ClientProvider)`、`baseInvoker := NewDaprActorInvoker(invProvider)`、`opProxy := NewDaprOperatorActorClient(invProvider)`，用 **`operatorsvc.NewIntentSettlementInvoker(baseInvoker, opProxy)`** 包装调用器，前置合并 **`relay.WithClassifier(operatorsvc.ClassifyOperatorIntentVerdict)`** 与 `cfg.RelayOptions`，构造 `bus, err := relaybus.NewR42DaprRelayBus(pubProvider, settlementInvoker, opts...)`；
       2. **再注册 4 个 `r42` Actor 工厂**：构造 `reminders := &nibserver.DaprReminderScheduler{ClientProvider: cfg.ClientProvider}`，为 `ConfigActor`/`OperatorActor`/`EventJournalActor`/`RunActor` 传入完整 `actorrt.Config`（`ActorType`、`RelayPublisher: bus`、`HasDaprClient: cfg.ClientProvider != nil`、`ReminderScheduler: reminders`）与对应 `New*Logic()`；4 个包装壳均复刻 `nib/server.hostedDependencyGateActor` 双钩子模式——缓存 `fallback actor.StateManagerContext`，提供共享 `installStateManager(sm)` 仅在 `provider != nil && a.ID() != ""` 且 `c := provider(); c != nil` 时绑定 **`daprhost.NewActorStateManager(actorType, a.ID(), c)`**（否则回退 `sm`），并在 `SetID`（当 `fallback != nil` 时）与 `SetStateManager` 双点触发；
       3. **注册独立防冲突 PubSub 路由**：调用 `svc.AddTopicEventHandler` 订阅 `PubSubName` 上的 `relaybus.TopicActorBus`（`Route: "/pubsub/r42-actor-bus"`）与 `relaybus.TopicActorWake`（`Route: "/pubsub/r42-actor-wake"`），绝不与 `nib/server` 的 `/pubsub/sofa-actor-*` 路由冲突。
  3. **非覆写式 `SidecarSupervisor`（`internal/controlplane/host/sidecar.go`）**：
     - 不调用会覆写 `r42` 清单的 `daprhost.Manager.Start()`；定义可注入接口 `SidecarSupervisor{Start(ctx context.Context, spec SidecarSpec) (daprclient.Client, error); Stop(ctx context.Context) error}` 与 `SidecarSpec{StateDir, AppID, AppPort, ComponentsDir, ConfigPath, AppAPIToken, DaprAPIToken, ExternalSchedulerAddr, DaprdBin, SchedulerBin string}`；
     - 生产实现 `ExecSidecarSupervisor`：直接以 `--resources-path=<spec.ComponentsDir>`、`--config=<spec.ConfigPath>`、`--app-id=<spec.AppID>`、`--app-port=<spec.AppPort>`、`--dapr-listen-addresses=127.0.0.1` 及隔离环境变量 `APP_API_TOKEN`/`DAPR_API_TOKEN` 启动本地 `scheduler`（当 `ExternalSchedulerAddr == ""`）与 `daprd`，健康探针就绪后返回绑定 `DaprAPIToken` 的 `daprclient.Client`，`Stop` 执行有界停机（超时 `5s` 兜底强杀）并关闭日志句柄（零 `goleak`）。
  4. **双模式 `ControlPlaneHost` 生命周期装配（`internal/controlplane/host/runtime.go`）**：
     - **冻结 `HostRuntimeConfig`**：
       - `HostConfig bootstrap.HostConfig`（含 `Mode`、`StateDir`、`NibEndpoint`、集群 PG/Redis `secretKeyRef`、`SecretStoreName`）；
       - `AppID string`（缺省：`ModeDev` 默认 `"r42-dev"`、`ModeCluster` 默认 `"r42-server"`）、`PublicAddr string`（默认 `"127.0.0.1:0"`）、`InternalAddr string`（默认 `"127.0.0.1:0"`）、`ExplicitServerToken string`、`NibToken string`、`AllowHostSandbox bool`、`DisableWebUI bool`、`PruneInterval time.Duration`、`ReconcileInterval time.Duration`；
       - `SecretCipher bootstrap.SecretCipher`（可选，测试或外部 KMS 注入）、`MasterKeySecretRef string`（`ModeCluster` 未注入 `SecretCipher` 时从 `SecretStoreName` 拉取主密钥的条目名，缺省 `"masterEncryptionKey"`）；
       - `Sidecar SidecarSupervisor`（默认 `NewExecSidecarSupervisor()`）；`EnvLookup func(string) (string, bool)`（仅 `ModeDev` 生效，`ModeCluster` 强制忽略传 `nil`）；`NowFn func() time.Time`；
     - **冻结 `Start(ctx)` 严格启动序与按模式分流**：
       1. 调用 `bootstrap.PrepareHostComponents(cfg.HostConfig)` 与 `bootstrap.EnsureServerToken(cfg.HostConfig.StateDir, cfg.ExplicitServerToken)`；预生成 32 字节随机 hex `appAPIToken` 与 `daprAPIToken`；
       2. 构造内部回调服务并解析具体 loopback `appPort`：
          - **`ModeDev`（单宿主共置）**：写出 `ModeDev` 专用 `nib-compat-pubsub.yaml`（`pubsub.in-memory` 供嵌入式 `nib` `ProcessRegistryActor` 使用，绝不修改 `025` 预渲染的 `r42-*` 文件）；初始化本地 `blob.NewFileStore(filepath.Join(cfg.HostConfig.StateDir, "blobs"))`；以完整必填配置构造 `nibserver.New(nibserver.Config{PublicAddr, InternalAddr, APIToken: serverToken, AppAPIToken: appAPIToken, DevMode: true, DisableWebUI: cfg.DisableWebUI, WebUI: webui.NewHandler()/*当!DisableWebUI*/, Tasks: nibserver.DaprTaskClient{ClientProvider: cp}, DepGate: nibserver.DaprDepGateClient{ClientProvider: cp}, Registry: nibserver.DaprRegistryClient{ClientProvider: cp}, Workers: nibserver.DaprWorkerInvoker{ClientProvider: cp, APIToken: daprAPIToken}, Dispatcher: &nibserver.Dispatcher{}, BlobStore: localBlobStore, Clock: nowFn, ActorHost: &nibserver.ActorHostConfig{ClientProvider: cp}, RegisterInternal: registerR42})`；调用 `embeddedNib.StartInternal(ctx)` 获取实际内部端口 `appPort`；
          - **`ModeCluster`（`--nib-endpoint` 纯远端）**：校验 `NibEndpoint != ""` 与 `NibToken != ""`（任一为空 Fail-Closed 报错）；显式 `net.Listen("tcp", cfg.InternalAddr)` 解析具体 `appPort`，通过 `daprhttp.NewServiceWithMux` + 常量时间 `dapr-api-token` 校验中间件（对照 `appAPIToken`，绝不污染全局 `os.Setenv`）挂载并调用 `RegisterR42Actors`（**零嵌入式 `nib` Actor、零嵌入式 `nib/webui`**），启动内部 HTTP 回调监听；
       3. 启动 `SidecarSupervisor.Start(ctx, spec)` 并将返回的 `daprclient.Client` 原子写入 `ClientProvider`；
       4. **按模式解析 `SecretCipher`（严格对齐分片 `025` 契约）**：
          - `ModeDev`：若 `cfg.SecretCipher == nil`，从 `prepared.MasterKeyPath` 调用 `bootstrap.LoadMasterKeyFromFile` 构造 `bootstrap.NewAESGCMKeyring(1, map[int][]byte{1: key})`；
          - `ModeCluster`：**严禁读取空的 `prepared.MasterKeyPath`**；若 `cfg.SecretCipher != nil` 直接使用；否则经刚就绪的 `daprClient.GetSecret(ctx, cfg.HostConfig.SecretStoreName, masterKeyRef, nil)` 拉取并解码 32 字节主密钥构造 `AESGCMKeyring`，缺失或非法时 Fail-Closed 报错并触发回滚；
       5. **`ModeDev` 暴露公开端并构造 `nibclient`**：`ModeDev` 调用 `embeddedNib.StartPublic(ctx)` 后构造 `nibclient.New("http://"+embeddedNib.PublicAddr(), serverToken)`（`PublicAddr()` 返回该地址）；`ModeCluster` 直接构造 `nibclient.New(cfg.HostConfig.NibEndpoint, cfg.NibToken)`（`PublicAddr()` 返回 `""`）；
       6. 经 4 个 Dapr Proxy 初始化 `ConfigService.Init(ctx)`（触发 `026` 模式冲突 Fail-Closed 校验）、`JournalService.Init(ctx, 0)`、`OperatorService`，并启动后台循环（`ModeDev` 另启 `embeddedNib` `Dispatcher.Run(dispatchCtx)`、`PruneLoop`、`ReconcileLoop`）；
       7. **启动失败全量回滚与幂等有序停机 `Stop(ctx)`**：启动任一步失败立即逆序回收已启动资源；`Stop(ctx)` 按 `停后台循环(含 ModeDev Dispatcher) → 关 RelayBus → 停公开/内部监听 → 停 SidecarSupervisor` 顺序幂等关闭（零 `goleak`）。
- **严禁触碰的禁区**：
  - 严禁调用 `daprhost.Manager.Start()` 覆写 `025` 预渲染的 `r42` 组件清单；
  - 严禁在 `ModeCluster` 下读取 `prepared.MasterKeyPath`、挂载嵌入式 `nib` Actor/`nib/webui` 或透传宿主机 `EnvLookup`；
  - 严禁在本片实现 `r42` 业务 HTTP REST 路由（Stage 5）或真实 `daprd` 二进制 E2E（分片 `031`）；
  - 严禁导入 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}`（仅允许 `sofa/nib/...`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/controlplane/host/dapr_proxy.go` | 四大 `r42` Actor Dapr Proxy、`InvokerProviderFromClient` 与双包装 `ErrGuardRejected` 解码 |
| Create | `internal/controlplane/host/actor_registry.go` | `RegisterR42Actors`（`IntentSettlementInvoker` + 4 Actor 双钩子工厂 + `/pubsub/r42-actor-*` 订阅） |
| Create | `internal/controlplane/host/sidecar.go` | `SidecarSupervisor` 接口与非覆写式 `ExecSidecarSupervisor`（`--resources-path` + 令牌隔离） |
| Create | `internal/controlplane/host/runtime.go` | 双模式 `ControlPlaneHost` 严格启动序（`ModeDev` 共置 `r42+nib+webui` vs `ModeCluster` 纯远端与 SecretStore 主密钥）及回滚/停机 |
| Create | `internal/controlplane/host/host_test.go` | 基于桩 `SidecarSupervisor` 与进程内 `common.Service` 的双模式装配、Proxy 保真与 5 探针对抗测试 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **Proxy 与 Actor 注册单测（`internal/controlplane/host/host_test.go`）**：
   - 编译期静态断言 4 个 Proxy 分别实现 `configsvc`/`operatorsvc`/`journalsvc`/`runsvc` 客户端接口；`InvokerProviderFromClient` 在返回 `nil` 时不触发 typed-nil；
   - 经 fake `DaprInvoker` 路由至真实 `MemHarness` Actor，验证 JSON 往返成功，且远端返回 `ErrGuardRejected` 经双包装后同时满足 `errors.Is(err, actorrt.ErrGuardRejected)` 与保留底层错误；
   - `RegisterR42Actors` 在 fake `common.Service` 上精确注册 4 个 Actor 工厂与 `/pubsub/r42-actor-bus`、`/pubsub/r42-actor-wake` 订阅，且验证 `SetStateManager` 先于 `SetID` 调用时双钩子仍正确绑定 `daprhost.NewActorStateManager`。
2. **`TestControlPlaneHost_Adversarial`（5 探针，使用桩 `SidecarSupervisor` 驱动真实 `bootstrap` + `nib/server` + `nib/webui`）**：
   - Probe 1（`ModeDev` 单宿主共置 + `nib/webui` 可达）：验证启动序 `StartInternal → Sidecar.Start → StartPublic`、`SidecarSpec.ComponentsDir` 中 `r42-statestore.yaml`/`r42-pubsub.yaml` 未被覆写、公开端 `/` 返回 `200 OK`、`NibClient().BaseURL == "http://" + host.PublicAddr()`；
   - Probe 2（`ModeCluster` 严格隔离与 SecretStore 主密钥）：`ModeCluster` 缺失 `NibEndpoint`/`NibToken` 或 `GetSecret` 缺失主密钥时 Fail-Closed 报错并回滚；配置齐全启动后断言未读取 `MasterKeyPath`、`PublicAddr() == ""`、未启动嵌入式 `nib/webui`、`NibClient().BaseURL == cfg.HostConfig.NibEndpoint`，且注入 `EnvLookup` 零调用；
   - Probe 3（模式冲突 Fail-Closed 与全量回滚）：在已初始化为 `DEV` 的状态上以 `ModeCluster` 启动 → 触发 `configsvc.ErrModeConflict` 且回滚调用 `SidecarSupervisor.Stop`（零 `goleak`）；
   - Probe 4（`SidecarSupervisor.Start` 失败回滚）：注入 `Sidecar.Start` 错误 → 断言内部监听关闭、未残留后台循环且 `goleak.VerifyNone(t)` 零泄漏；
   - Probe 5（幂等 `Stop` 与并发安全）：启动后并发两次调用 `Stop(ctx)` 均返回 `nil`，`-race` 零竞争且 `goleak.VerifyNone(t)` 零泄漏。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/controlplane/host/...`（CGO 可用时带 `-race`）全绿且 `goleak` 零泄漏。
2. 零 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}` 导入，零修改 Stage 1 冻结产物。
3. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
