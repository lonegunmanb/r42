# 分片 031：Stage 4 双模式等价性、换机续跑与全局控制 E2E 验收

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、III、IV、V、VI）与 [docs/architecture-contract.md](../architecture-contract.md)（§1、§2、§4、§5.3）。
> **所属阶段**：Stage 4（Dapr 宿主装配与双模式 `nib` 调度闭环 · 第 7 片 / Stage 4 收口片）
> **前置依赖**：Stage 1（`005`–`010`）、Stage 2（`011a`–`016`）、Stage 3（`017`–`024b`）、Stage 4（`025`–`030`）
> **工作量预算**：`C=3 (基于 SidecarSupervisor 内存桩的双模式真实控制面测床与 nibexec 桥接驱动 / 双模式 100% 输出等价性与安全隔离验收 / 换机续跑+3步确认崩溃恢复+全局控制与 Diverge 联合验收), B=3 (internal/controlplane/host + internal/controlplane/{runsvc,operatorsvc,journalsvc,configsvc} + nib/server 与 nibexec.ServeListener 真实边界), L=0 (纯新增测试包 internal/controlplane/e2e，零存量生产代码改写), S=3 (ModeDev 共置 vs ModeCluster 远端等价与安全隔离 / 跨 Worker 删目录换机续跑 + AckTaskTerminal 崩溃补确认 / 全局 PAUSE-RESUME-ESTOP 终态免疫 + EventJournal gap 围栏与 Diverge 零重跑), G=2 (Stage 4 跨层全链路 E2E 验收与 check-go-quality --full 全门禁) => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在新建纯测试包 **`internal/controlplane/e2e/`** 中构建零外部进程/容器/云服务依赖的 Stage 4 端到端验收测床（默认 `go test ./...` 耗时 `< 10s`，绝不进入 `scripts/slow-test-allowlist.txt`），全程零修改生产代码（`L=0`），端到端验证双模式（`ModeDev` 单宿主共置 vs `ModeCluster` 远端 `--nib-endpoint`）100% 输出等价性、跨 Worker 故障切换、3 步 `AckTaskTerminal` 崩溃续传、全局 `PAUSE`/`RESUME`/`ESTOP` 与 `Diverge` 零重跑闭环：
  1. **基于 `host.SidecarSupervisor` 内存桩的双模式测床与 `nibexec` 桥接（`internal/controlplane/e2e/harness_test.go`）**：
     - 挂载 `TestMain` + `goleak.VerifyTestMain(m)` 全局零 goroutine 泄漏守护；
     - **进程内 `fakeSidecarSupervisor`（实现 `030` 冻结的 `host.SidecarSupervisor`，驱动真实 `host.NewHost` 内建的 `R42DaprRelayBus`）**：
       - `Start(ctx, spec host.SidecarSpec)` 返回进程内 `daprclient.Client` 桩：
         - `PublishEvent(ctx, pubsubName, topicName, data, ...)`：将事件以 CloudEvent HTTP POST 转发至 `ControlPlaneHost` 已监听的 `http://127.0.0.1:<spec.AppPort>/pubsub/r42-actor-bus`（或 `/pubsub/r42-actor-wake` 及 `nib` 的 `/pubsub/sofa-actor-*`），携带 `dapr-api-token: <spec.AppAPIToken>`，并提供 `WaitPubSubIdle(ctx)` 供测试确定性等待异步投递与 `AckOutbox → AckRunIntent` 结算；
         - `InvokeActor` + 内存 Actor 状态表：路由 `r42` 4 Actor（与 `nib` 3 Actor）调用并维护持久化状态，暴露 `DeactivateRunActor(runID)` 驱逐内存 `RunActor` 实例而保留持久化状态以模拟真实冷启动重载；
         - `GetSecret(ctx, storeName, key, nil)`：为 `ModeCluster` 返回确定性 32 字节加密主密钥；
     - **`StartDevStack(t, envMap)`**：以完整字段构造 `host.NewHost(host.HostRuntimeConfig{HostConfig: bootstrap.HostConfig{Mode: bootstrap.ModeDev, StateDir: t.TempDir()}, PublicAddr: "127.0.0.1:0", InternalAddr: "127.0.0.1:0", DisableWebUI: false, Sidecar: fakeSidecar, EnvLookup: mapLookup, NowFn: virtualClock})`；
     - **`StartClusterStack(t, allowHostSandbox, spyEnvLookup)`**：先用独立 `StateDir`、独立 `blob.FileStore`、独立 `APIToken` 与独立内存 `nib` 3 Actor 桩启动远端 `nib/server`（获取其 `PublicAddr` 作为 `NibEndpoint`），再构造 `host.NewHost(host.HostRuntimeConfig{HostConfig: bootstrap.HostConfig{Mode: bootstrap.ModeCluster, StateDir: t.TempDir(), NibEndpoint: remoteURL, PostgresConnectionStringRef: "pg-conn-ref", RedisAddr: "127.0.0.1:6379", RedisPasswordRef: "redis-pass-ref", SecretStoreName: "cluster-secrets"}, NibToken: remoteToken, AllowHostSandbox: allowHostSandbox, Sidecar: fakeSidecar, EnvLookup: spyEnvLookup, NowFn: virtualClock})`；
     - **测试内 `nibexec` 桥接驱动器与故障注入装饰器**：复用分片 `024a` 导出的 `nibexec.ServeListener` + 共享测床 `blob.FileStore` 的测试内 `RuntimeServiceServer` 枢纽，将 `Dispatcher` 提交的 `model.TaskSpec` 转为 `nibexecutorv1.AssignedTask` 下发至随机环回端口上的 `WorkerA`/`WorkerB`（确定性 fake `research.SessionOpener`），并将终态转为 `task.TerminalReceipt` 回灌 `Dispatcher.AdoptTerminalReceipt`；提供测试内装饰器 `faultInjectNibClient`（仅首次 `AckTaskTerminal` 返回错误，后续透传真实 `host.NibClient()`）；所有测床经 `t.Cleanup` 自动调用 `host.Stop(ctx)`。
  2. **双模式 100% 输出等价性与安全隔离验收（`internal/controlplane/e2e/dual_mode_equivalence_test.go`，`t.Parallel()`）**：
     - 固定相同 `runID`、相同虚拟时钟 `virtualClock`、相同确定性执行器输出与同一份 4 节点（`research.static.a` → `research.static.b` 引用 `a.artifact` → `s3_folder.out`，加并行兄弟 `research.static.c`）+ 敏感 `output` 的 `.r42plan`，分别在 `StartDevStack` 与 `StartClusterStack(t, false, spyEnv)` 上运行 `AdmitRun` → `StartRun` → `SyncPlannedTopology` → `StepOnce` / 执行 / `AdoptTerminalReceipt` → `FinishRun`：
       - **100% 等价断言**：双模式下 `RunActor.GetRunState` 全部节点终态（`SUCCEEDED`、`AckPending == false`）、`OperatorActor.GetGlobalState` 目录终态、`applyeval.EvalOutputs` 输出值与敏感标记、`nib` `GetRunTopology` 拓扑结构（`Namespace == "r42"`, `Service == "r42"`）完全等价；
       - **双模式安全边界断言**：
         - `ModeDev`：`host.PublicAddr() != ""` 且 `GET /` 返回 `200 OK`（`nib/webui` 可达），未托管 Secret 受控回退 `EnvLookup` 返回 `SourceDevEnvFallback`；
         - `ModeCluster`：`host.PublicAddr() == ""`（无嵌入式 UI），`spyEnv` 调用计数严格为 `0` 且 `ResolveSecret` 返回 `configsvc.ErrSecretNotFound`；在独立子用例/独立 Run 上提交含 `sandbox.runtime == "host"` 的计划，断言 `allowHostSandbox == false` 时 Fail-Closed 返回 `runsvc.ErrHostSandboxDenied`（零 `DispatchNode` 与零 `SubmitTask` 副作用）。
  3. **换机续跑与 3 步确认崩溃恢复验收（`internal/controlplane/e2e/failover_and_ack_test.go`，`t.Parallel()`）**：
     - **场景 A（跨 Worker `SIGKILL` 等价续跑 + 3 步 `AckTaskTerminal` 崩溃补确认）**：
       - `WorkerA`（经 `nibexec.ServeListener` 拉起）执行 `r42.research.v1` 完成 `collection` + `collection_qc` 并经 `SaveCheckpoint` 落盘后，取消 `WorkerA` `ctx` 并执行 `os.RemoveAll(workerADir)` 彻底删除旧工作目录；
       - `WorkerB` 在全新目录凭同 `(TaskID, Generation)`（`RequeueOnWorkerLoss == true`）与 `WorkerA` 留存的 `CheckpointSeq`/`CheckpointDigest`/`CheckpointBlobKey` 续跑完成，产出 `TerminalReceipt`；
       - 挂载 `faultInjectNibClient` 使首次 `AckTaskTerminal` 失败（验证 `AckPending == true` 且 `FinishRun` 拒绝），调用 `stack.DeactivateRunActor(runID)` 重建 `RunActor` 后调用 `RecoverPendingAcks` → 补确认成功、清除 `AckPending` 并完成 `FinishRun`。
  4. **全局控制、`EventJournal` `gap` 与 `Diverge` 联合验收（`internal/controlplane/e2e/control_and_diverge_test.go`，`t.Parallel()`）**：
     - **场景 B（严格对齐 `RunActor.OnPauseRun` 守卫的全局 `PAUSE`/`RESUME`/`ESTOP` + 终态免疫 + `EventJournal` `gap`）**：
       1. 准入 `r1`（存在在途 `DISPATCHED` 节点，处于 `RUNNING`）与 `r2`（已 `SUCCEEDED`），触发 `OperatorService.TriggerGlobalPause` → `WaitPubSubIdle` → 断言 `r1` 进入 `PAUSING`、`PendingIntent["r1"]` 经 `AckOutbox → AckRunIntent` 自动结算、`r2` 保持 `SUCCEEDED` 免疫；
       2. 排空 `r1` 在途节点并 `SettlePause`（`r1 → PAUSED`），触发 `OperatorService.TriggerGlobalResume`（`r1 → RUNNING`），再派发下一个在途节点，随后触发 `OperatorService.TriggerGlobalEStop` → `WaitPubSubIdle` → 断言在途中的 `r1` 立即由 `RUNNING → PAUSED`（`PendingIntent` 结算）、`r2` 仍保持 `SUCCEEDED` 免疫；
       3. 另行验证在 `PAUSING` 态直接重发 `ESTOP` 时被 `RunActor` 拒收（`ErrGuardRejected`）并由 `ClassifyOperatorIntentVerdict` 判为 `AckStaleOrDeleted` 完成结算（绝不形成毒丸死循环）；
       4. 记录旧游标后调用 `JournalService.BumpEpoch`，以旧游标调用 `JournalService.Query` 断言 `Truncated == true` 显式 `gap` 围栏；
     - **场景 C（`Diverge` 零重跑克隆与 `RunStore` 拓扑刷新）**：
       - 对已完成的 `A -> B -> C` Run 调用 `runsvc.CloneOrDiverge`（覆写 `B` 的 `qc { max_rounds = 4 }`），断言新 Run 中 `A` 以 `ArtifactPinned == true` 零 `nib` 提交直接处于 `SUCCEEDED`，`B` 与 `C` 经 `Dispatcher.StepOnce` 正常派发并读取 `A` 钉住产物完成，且 `SyncPlannedTopology` 同步刷新 `nib` `RunStore`。
- **严禁触碰的禁区**：
  - 严禁修改任何生产代码包或 Stage 1 冻结的 `contracts/actors/*` / `internal/actor/gen/*` / `verification/tla/generated/*`；
  - 严禁在默认 `go test ./...` 中依赖真实 `daprd`、Docker/Podman、PostgreSQL、Redis 或公网 LLM API；
  - 严禁将 `internal/controlplane/e2e` 加入 `scripts/slow-test-allowlist.txt`（严格 `< 10s`）；
  - 严禁导入 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}`（仅允许 `sofa/nib/...`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/controlplane/e2e/harness_test.go` | `fakeSidecarSupervisor` 双模式测床、`nibexec` 桥接驱动器与 `goleak.VerifyTestMain` 守护 |
| Create | `internal/controlplane/e2e/dual_mode_equivalence_test.go` | 双模式 100% 输出等价性与安全隔离（`nib/webui`、`EnvLookup`、`ErrHostSandboxDenied`）并行验收 |
| Create | `internal/controlplane/e2e/failover_and_ack_test.go` | 场景 A：跨 Worker 删目录换机续跑与 3 步 `AckTaskTerminal` 崩溃补确认并行验收 |
| Create | `internal/controlplane/e2e/control_and_diverge_test.go` | 场景 B 全局 `PAUSE`/`RESUME`/`ESTOP` + `EventJournal` `gap`、场景 C `Diverge` 零重跑克隆与 `RunStore` 刷新 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **双模式等价与安全隔离测试（`dual_mode_equivalence_test.go`）**：固定 `runID`/虚拟时钟/确定性执行器，断言同一 4 节点 `.r42plan` 在 `ModeDev` 与 `ModeCluster` 产出的 `RunState`、`Operator` 目录、`EvalOutputs`（含敏感标记）与 `nib` `GetRunTopology` 100% 等价；同时断言 `ModeDev` 暴露 `nib/webui` 与受控 `EnvLookup`、`ModeCluster` 零嵌入式 UI、`spyEnv` 调用计数 `== 0`，且独立子用例中未开 `--allow-host-sandbox` 时拒绝 `sandbox.runtime="host"`。
2. **故障恢复与 3 步确认测试（`failover_and_ack_test.go`）**：验证 `WorkerA` 删旧目录后 `WorkerB` 凭检查点同 `(TaskID, Generation)` 续跑，以及 `faultInjectNibClient` 注入首次 `AckTaskTerminal` 失败后经 `DeactivateRunActor` + `RecoverPendingAcks` 解锁 `FinishRun`。
3. **全局控制、`gap` 与 `Diverge` 测试（`control_and_diverge_test.go`）**：验证 `RUNNING → PAUSING → PAUSED → RUNNING → PAUSED(ESTOP)` 全链路结算、`PAUSING` 下重发 `ESTOP` 防毒丸、终态免疫、`BumpEpoch` `Truncated=true` `gap` 围栏，以及 `Diverge` 非重跑上游零提交快进与 `RunStore` 刷新。
4. **性能与并发泄漏门禁**：`go test -race -count=1 ./internal/controlplane/e2e/...`（CGO 可用时带 `-race`）总耗时 `< 10s`，零 `slow-test-allowlist.txt`，`goleak.VerifyTestMain(m)` 零 goroutine 泄漏。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/controlplane/...` 全绿且 `goleak` 零泄漏。
2. 零 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}` 导入，零修改 Stage 1 冻结产物。
3. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`（Stage 4 全部 7 个分片 `025`–`031` 完整收口）。
