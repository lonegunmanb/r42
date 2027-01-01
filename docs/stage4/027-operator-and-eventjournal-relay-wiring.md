# 分片 027：`OperatorActor` 与 `EventJournalActor` 宿主装配及 `r42` RelayBus Outbox 投递

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、III、V）与 [docs/architecture-contract.md](../architecture-contract.md)（§2.1、§4）。
> **所属阶段**：Stage 4（Dapr 宿主装配与双模式 `nib` 调度闭环 · 第 3 片）
> **前置依赖**：Stage 1（`007`、`008`、`009`、`010`）、Stage 4（`025`）
> **工作量预算**：`C=4 (R42DaprRelayBus 绑定 r42-pubsub 与三态去重 / 可注入 RelayBusOption 的 InMemoryBus / JournalService 门面与 TTL 清理循环 / OperatorService 与基于 AckOutbox 结算通道的异步对账器), B=3 (nib/actor/relay.RelayBus + internal/actor/gen/operator + internal/actor/gen/eventjournal), L=0 (纯新增控制面装配包，零存量业务包改写), S=4 (三态 outbox 去重防重试误丢 / RunActor PauseRunAck 与 ErrGuardRejected 分类防毒丸 / 并发冷启动 Init 与跨 epoch gap 围栏 / 后台清理与对账循环幂等退出零 goleak), G=0 (纯内存 MemHarness + InMemoryBus + NewTurnLockedInvoker 确定性验证，无 specgen/TLA+ 变更与真实 daprd 依赖) => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在 Stage 1 `OperatorActor("global")`（`007`）与 `EventJournalActor("global")`（`009`）纯状态机之上，装配 `r42` 控制面服务门面与跨 Actor 异步投递总线，打通“全局控制命令 → 事件日志审计 → 非阻塞 Outbox 投递 `RunActor` → `AckOutbox` 转译 `AckRunIntent` 结算与冷启动恢复”闭环：
  1. **`r42` Relay 总线包（`internal/controlplane/relaybus/`）**：
     - **品牌常量真源**：复用仓库真源 `brand.DefaultR42().PubSubName`（`"r42-pubsub"`），导出 `DefaultPubSubName = "r42-pubsub"`（单测断言其等于 `brand.DefaultR42().PubSubName`）、`TopicActorBus = "r42.actor.bus"`、`TopicActorWake = "r42.actor.wake"`；
     - **`R42DaprRelayBus`（`dapr_bus.go`）**：
       - 上游 `nib/actor/relay.NewDaprRelayBus` 硬编码 `"sofa-pubsub"` 且无覆写选项，因此本包直接组合上游传输无关核心 `*relay.RelayBus`（`relay.NewRelayBus(invoker, relayOpts...)`、`relay.EventPublisher`、`relay.Publisher`）；
       - 构造器签名：`NewR42DaprRelayBus(clientProvider func() relay.EventPublisher, invoker relay.ActorInvoker, opts ...DaprBusOption) (*R42DaprRelayBus, error)`，支持 `WithPubSubName(name string)`、`WithInboxCapacity(n int)`、`WithRelayOptions(opts ...relay.RelayBusOption)`；
       - **非阻塞重试策略**：在构造内嵌 `*relay.RelayBus` 时默认前置注入无阻塞 `relay.WithRetryWait(func(context.Context, time.Duration) error { return nil })`（允许调用方通过 `WithRelayOptions` 覆写），防止 `DispatchOutbox` 在 Dapr PubSub HTTP 回调中阻塞 5s；
       - **三态 Outbox 去重收件箱（对齐 `nib/actor/relay/outbox_inbox.go`）**：按 `senderType + "\x00" + senderID + "\x00" + messageID` 跟踪 `inFlight` / `settled` 状态；投递前占用 `inFlight`，若 `DispatchOutbox` 返回 `retry == true || err != nil` 则**释放该键**以允许对账器后续重试，仅在 `retry == false && err == nil` 终结后标记 `settled`（满容量 `4096` 时按 FIFO 驱逐最旧项）；`HandleWakeEvent` 按 `event.ID` 做有界 FIFO 去重；两者均向 Dapr 返回 `(false, nil)` 避免 `pubsub.in-memory` 忙等重试；
       - `PublishOutbox`/`PublishWake` 使用 `context.WithoutCancel(ctx)` + `protocol.DefaultRelayPublishTimeout` 发布到 `b.pubsub` 与 `TopicActorBus`/`TopicActorWake`；
     - **可配置 `InMemoryBus`（`inmemory_bus.go`）**：
       - 因上游 `relay.NewInMemoryBus` 写死 `NewRelayBus(invoker)` 无法注入 `relay.RelayBusOption`，本包提供薄封装 `InMemoryBus`（内嵌 `*relay.RelayBus` + 有界工作池 + `PublishOutbox`/`PublishWake`/`WaitIdle(ctx)`/`Close()`），构造器 `NewInMemoryBus(invoker relay.ActorInvoker, opts ...InMemoryBusOption) (*InMemoryBus, error)` 支持 `WithWorkers(n int)`、`WithPublishTimeout(d time.Duration)`、`WithInMemoryRelayOptions(opts ...relay.RelayBusOption)`。
  2. **`EventJournalActor("global")` 控制面门面与 TTL 清理（`internal/controlplane/journalsvc/service.go`）**：
     - 定义 5-RPC 薄接口 `EventJournalClient`（与 `*eventjournal.EventJournalActor` 签名 1:1 对齐：`InitJournal`、`AppendEvent`、`PruneExpired`、`BumpEpoch`、`QueryEvents`）；
     - 构造器：`NewService(actor EventJournalClient, nowFn func() time.Time) (*Service, error)`（`actor == nil` 返回错误，`nowFn == nil` 默认 `time.Now`）；
     - `Init(ctx context.Context, ringCap int) error`：
       1. 先调用 `QueryEvents(ctx, ejdomain.QueryEventsRequest{Cursor: "", MaxEvents: 1, NowUnix: nowFn().Unix()})`，直接判断强类型字段 `resp.JournalEpoch >= 1`——若已初始化直接幂等返回 `nil`；
       2. 否则调用 `InitJournal(ctx, ejdomain.InitJournalRequest{RingCap: effectiveCap})`（`ringCap <= 0` 默认 `ejdomain.DefaultRingCap = 2048`）；
       3. 若并发启动导致 `errors.Is(err, actorrt.ErrGuardRejected)`，再复查一次 `QueryEvents` 确认 `resp.JournalEpoch >= 1` 后返回 `nil`；
     - `Append(ctx, entry ejdomain.Entry) (*ejdomain.AppendEventResp, error)`（若 `TimestampUnix == 0` 注入 `nowFn().Unix()`）、`Query(ctx, cursor string, maxEvents int) (*ejdomain.QueryEventsResp, error)`（注入 `NowUnix`，完整透传 `Truncated=true` 与 `ejdomain.ErrMalformedCursor`）、`BumpEpoch(ctx) (*ejdomain.BumpEpochAck, error)`；
     - `PruneOnce(ctx) (pruned int, err error)`：循环调用 `PruneExpired(ctx, ejdomain.PruneExpiredRequest{NowUnix: nowFn().Unix()})`，`PruneOneRemaining` 计 `+1` 并继续、`PruneEmptied` 计 `+1` 并停止、`PruneNone` 不计数并停止（单轮硬上限 `ejdomain.DefaultRingCap`）；
     - `StartPruneLoop(ctx context.Context, interval time.Duration) (stop func())`：`interval <= 0` 默认 `5 * time.Minute`；`stop()` 幂等且阻塞等待后台 goroutine 完整退出（`ctx.Done()` 同样退出，零 `goleak`）。
  3. **`OperatorActor("global")` 控制面门面、结算器与冷启动对账（`internal/controlplane/operatorsvc/`）**：
     - **`OperatorService`（`service.go`）**：
       - 定义 9-RPC 薄接口 `OperatorActorClient`（与 `*operator.OperatorActor` 签名 1:1 对齐）与 1 方法审计汇接口 `JournalSink{Append(ctx context.Context, entry ejdomain.Entry) (*ejdomain.AppendEventResp, error)}`；
       - 构造器：`NewService(op OperatorActorClient, publisher relay.Publisher, journal JournalSink, nowFn func() time.Time) (*Service, error)`——`op == nil` 或 `publisher == nil` 返回错误；`journal == nil` 允许（跳过审计便于纯控制单测）；`nowFn == nil` 默认 `time.Now`；
       - **提交后副作用失败语义**：`OperatorActor` 写 RPC 已持久化成功后，若 `journal.Append` 或 `ReconcileAllPending` 失败，记录 `slog.Warn` 并**返回已提交的 `ack` 与 `nil` 错误**（避免调用方误以为全局模式未切换而重复触发；未投递意图由对账循环自动补发）；
       - 公开方法签名、时间戳注入与审计 `Entry.Data` JSON 契约：
         - `AdmitRun(ctx, runID string) (*operator.AdmitRunAck, error)`：向 `AdmitRunRequest` 注入 `CreatedAtUnix = nowFn().Unix()`、`UpdatedAtUnix = nowFn().Unix()`；成功后写 `Name="run.admitted"`、`EventID=fmt.Sprintf("op:admit:%s", runID)`、`RunID=runID`、`Data={"run_id":runID}`；锁态透传 `actorrt.ErrGuardRejected`；
         - `TriggerGlobalPause(ctx, reason string) (*operator.GlobalModeAck, error)` / `TriggerGlobalEStop(ctx, reason string) (*operator.GlobalModeAck, error)` / `TriggerGlobalResume(ctx, reason string) (*operator.GlobalModeAck, error)`：调用对应 `OperatorActor` RPC（`operator.GlobalModeRequest{}`），写 `Name="operator.global_mode.changed"`、`EventID=fmt.Sprintf("op:mode:%d", ack.GlobalEpoch)`、`Data={"mode":ack.GlobalMode,"epoch":ack.GlobalEpoch,"reason":reason}`，随即调用 `ReconcileAllPending(ctx)`；
         - `ReportRunStatus(ctx, runID, state string, rev int) (*operator.ReportRunStatusAck, error)`：注入 `UpdatedAtUnix = nowFn().Unix()`；成功后写 `Name="run.status.reported"`、`EventID=fmt.Sprintf("op:status:%s:%d", runID, rev)`、`RunID=runID`、`Data={"run_id":runID,"status":state,"rev":rev}`；
         - `ListRuns(ctx) (*operator.ListRunsResp, error)` / `GetGlobalState(ctx) (*operator.GetGlobalStateResp, error)`：只读委托；
     - **冷启动与周期对账器（`reconciler.go`）**：
       - `ReconcileAllPending(ctx context.Context) (dispatched int, err error)`：
         1. 调用 `op.GetGlobalState(ctx, operator.GetGlobalStateRequest{})` 获取完整快照（含 `GlobalMode`、`GlobalEpoch`、`Runs`、`PendingIntent`、`IntentEpoch`）；
         2. 遍历 `state.Runs`，跳过终态（`SUCCEEDED`/`FAILED`）；对 `state.IntentEpoch[run.RunID] < state.GlobalEpoch` 的 Run 调用 `op.ReconcileRunIntent(ctx, operator.ReconcileRunIntentRequest{RunID: run.RunID})`（若并发终态/已推进返回 `actorrt.ErrGuardRejected` 则跳过不报错）；
         3. 若步骤 2 执行过至少一次 `ReconcileRunIntent`，重新调用一次 `op.GetGlobalState` 获取最新一致快照；
         4. 对每个非终态且 `PendingIntent[run.RunID] ∈ {"PAUSE","ESTOP","RESUME"}` 的 Run，构造 `protocol.OutboxEnvelope` 经 `publisher.PublishOutbox` 投递：
            - `MessageID = fmt.Sprintf("op-intent:%s:%d", runID, epoch)`
            - `Boundary = protocol.BoundaryNodeToRun`（命中 `nib/protocol` 标准转移表：`AckAccepted`/`AckDuplicateNoOp`/`AckStaleOrDeleted` 均触发 `ClearOutboxItem=true`）
            - `SenderActorType = "OperatorActor"`、`SenderActorID = "global"`（复用 `RelayBus.settleOutbox` 原生结算回调）
            - `TargetActorType = "RunActor"`、`TargetActorID = runID`
            - `TargetMethod = "PauseRun"`（`PAUSE` → `run.PauseRunRequest{PauseMode: "COOPERATIVE"}`；`ESTOP` → `run.PauseRunRequest{PauseMode: "IMMEDIATE"}`）或 `"ResumeRun"`（`RESUME` → `run.ResumeRunRequest{}`）；
       - `StartReconcileLoop(ctx context.Context, interval time.Duration) (stop func())`：冷启动立即执行一次 `ReconcileAllPending` 后按周期补发（`interval <= 0` 默认 `5 * time.Second`）；`stop()` 幂等且阻塞等待退出（零 `goleak`）；
     - **意图裁定与 `AckOutbox → AckRunIntent` 结算装饰器（`settlement.go`）**：
       - `ClassifyOperatorIntentVerdict(boundary protocol.HandoffBoundary, rawResp []byte, invokeErr error) protocol.AckVerdict`：
         1. 若 `invokeErr != nil`：命中 `errors.Is(invokeErr, actorrt.ErrGuardRejected)` 返回 `protocol.AckStaleOrDeleted`，否则委托 `relay.DefaultClassifyVerdict`；
         2. 若 `invokeErr == nil`：尝试将 `rawResp` 反序列化为 `run.PauseRunAck`（`PauseRun` 与 `ResumeRun` 均返回含 `RunStatus` 的响应），若 `ack.RunStatus != ""` 直接返回 `protocol.AckAccepted`；否则回退 `relay.DefaultClassifyVerdict`；
       - `NewIntentSettlementInvoker(target relay.ActorInvoker, op OperatorActorClient) relay.ActorInvoker`：
         - 拦截 `actorType == "OperatorActor" && method == "AckOutbox"`：反序列化 `protocol.AckOutboxReq`，校验 `"op-intent:"` 前缀后按**最后一个 `:`**（`strings.LastIndex`）拆分 `runID` 与正整数 `epoch`（兼容含 `:` 的 `runID`），调用 `op.AckRunIntent(ctx, operator.AckRunIntentRequest{RunID: runID, Epoch: epoch})`；若返回 `errors.Is(err, actorrt.ErrGuardRejected)`（已结算或旧 epoch）按幂等成功返回 `json(protocol.AckOutboxResp{Cleared: true})`；
         - 其他一切调用透传 `target.InvokeActor`。
- **严禁触碰的禁区**：
  - 严禁修改 Stage 1 冻结的 `contracts/actors/*_spec.go`、`internal/actor/gen/*/*.gen.go` 或 `verification/tla/generated/*`；
  - 严禁在本片实现 `RunActor` 与 `nib/client` 的任务派发桥（分片 `028`）或真实 `daprd` 进程托管（分片 `030`）；
  - 严禁导入 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}`（仅允许 `sofa/nib/...`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/controlplane/relaybus/dapr_bus.go` | `R42DaprRelayBus`（默认绑定 `brand.DefaultR42().PubSubName` 与无阻塞 retryWait）及三态 outbox 去重收件箱 |
| Create | `internal/controlplane/relaybus/inmemory_bus.go` | 支持注入 `RelayBusOption` 的薄封装 `InMemoryBus` 与 `WaitIdle`/`Close` |
| Create | `internal/controlplane/relaybus/dapr_bus_test.go` | PubSub 组件名/主题校验、瞬时失败释放重试键、终结去重与 `InMemoryBus` 收口单测 |
| Create | `internal/controlplane/journalsvc/service.go` | `EventJournalClient` 5-RPC 门面、并发幂等 `Init` 与 `PruneOnce`/`StartPruneLoop` |
| Create | `internal/controlplane/journalsvc/service_test.go` | 基于真实 `EventJournalActor` + `MemHarness` 的重启/并发幂等、72h TTL 清理、`gap` 围栏与 `goleak` 单测 |
| Create | `internal/controlplane/operatorsvc/service.go` | `OperatorActorClient` 9-RPC 门面、时间戳注入与全局控制审计联动 |
| Create | `internal/controlplane/operatorsvc/reconciler.go` | 基于 `GetGlobalState` 的冷启动 `ReconcileAllPending` 与周期对账循环 |
| Create | `internal/controlplane/operatorsvc/settlement.go` | `ClassifyOperatorIntentVerdict` 与 `AckOutbox → AckRunIntent` 结算装饰器 |
| Create | `internal/controlplane/operatorsvc/service_test.go` | 联合真实 `OperatorActor` + `RunActor` + `EventJournalActor` + `InMemoryBus` + `NewTurnLockedInvoker` 的 5 探针对抗测试 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **Relay 总线单测（`internal/controlplane/relaybus/dapr_bus_test.go`）**：
   - 验证 `DefaultPubSubName == brand.DefaultR42().PubSubName`（`"r42-pubsub"`），`PublishOutbox`/`PublishWake` 发布到 `r42-pubsub` 与 `r42.actor.{bus,wake}`；
   - 三态去重验证：首次投递返回瞬时错误（`AckRetryableError`）时收件箱释放该键、后续同 `MessageID` 重投成功投递并标记 `settled`，此后再次重投被安全跳过；`HandleOutboxEvent` 遇瞬时错误 0ms 返回不阻塞 5s。
2. **Journal 服务单测（`internal/controlplane/journalsvc/service_test.go`，挂载真实 `EventJournalActor` + `MemHarness`）**：
   - 冷启动 `Init(2048)` → `Append` → `SimulateDeactivate()` 重建 Actor → 再次 `Init(2048)`（以及并发双 goroutine 同时 `Init`）均幂等返回 `nil` 且保留原 `JournalEpoch`；
   - 虚拟时钟推进超过 `72h` 后 `PruneOnce` 计数精确等于过期条数且窗口归零；`BumpEpoch` 后旧游标返回 `Truncated=true`；`StartPruneLoop` 停止后 `goleak.VerifyNone(t)` 零泄漏。
3. **`TestOperatorService_Adversarial`（5 探针，位于 `internal/controlplane/operatorsvc/service_test.go`，挂载真实 `OperatorActor` + 真实 `RunActor` + 真实 `EventJournalActor` + `relaybus.NewInMemoryBus`（注入 `ClassifyOperatorIntentVerdict` 与 0ms `retryWait`） + `relay.NewTurnLockedInvoker`）**：
   - Probe 1（非阻塞回合锁 + 端到端下发与 `AckRunIntent` 结算）：先对 `RunActor` 执行 `InitRun` + `DispatchNode("n1")`（使其拥有在途节点），在 `NewTurnLockedInvoker` 强约束下触发 `TriggerGlobalPause` → `InMemoryBus.WaitIdle` → 断言 `RunActor` 进入 `PAUSING`、`OperatorActor` 的 `PendingIntent` 经 `AckOutbox → AckRunIntent` 清零、且 `EventJournal` 写入 `operator.global_mode.changed`；
   - Probe 2（终态 Run 免疫 + 含冒号 `runID` 兼容）：`r1:prod` 已 `SUCCEEDED`、`r2:prod` 仍 `RUNNING` 时触发 `TriggerGlobalEStop`，验证 `r2:prod` 立即转 `PAUSED` 且 `AckRunIntent` 正确解析含 `:` 的 `runID`，`r1:prod` 保持 `SUCCEEDED`；
   - Probe 3（`ErrGuardRejected` 结算防毒丸）：目标 `RunActor` 已被手动 `PauseRun` 后全局 `TriggerGlobalPause` 到达返回 `actorrt.ErrGuardRejected`，断言 `ClassifyOperatorIntentVerdict` 判为 `AckStaleOrDeleted` 并完成 `AckRunIntent` 结算；
   - Probe 4（冷启动恢复重对账）：首次 `PublishOutbox` 注入错误后 `SimulateDeactivate()` 重建 `OperatorActor`，重启后调用 `ReconcileAllPending` 自动补发并最终结算；
   - Probe 5（并发乱序上报与循环退出零泄漏）：并发 `ReportRunStatus`（乱序旧 `Rev` 被拒）与 `StartReconcileLoop` 幂等 `stop()`，`-race` 零竞争且 `goleak.VerifyNone(t)` 零泄漏。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/controlplane/relaybus/... ./internal/controlplane/journalsvc/... ./internal/controlplane/operatorsvc/...`（CGO 可用时带 `-race`）全绿且 `goleak` 零泄漏。
2. 零 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}` 导入，零修改 Stage 1 冻结产物。
3. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
