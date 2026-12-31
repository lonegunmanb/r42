# 分片 017：`r42 nib-executor` 隐藏子命令、`nib.executor.v1` v2 gRPC 服务与四阶段 `ExecutorSchema` 握手

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、VI）与 [docs/architecture-contract.md](../architecture-contract.md)（§1、§2.2、§3.1）。
> **所属阶段**：Stage 3（`r42 nib-executor` 数据面：Harness v2、宿主工具、只读 Final QC + Triage、检查点与 S3 · 第 1 片）
> **前置依赖**：Stage 0（`001`–`004`）、Stage 1（`005`）
> **工作量预算**：`C=3 (cmd/r42 nib-executor 隐藏入口与环回/UDS 监听 / Handshake 协议 v2 与四阶段 ExecutorSchema / 活跃执行表与同步流发射器分发骨架), B=2 (github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1 + nib/model + nib/grpcutf8 + nib/worker/executor/grpccontrol 边界 + cmd/r42 入口边界), L=0 (纯新增 internal/nibexec 包 + cmd/r42/main.go 75 LOC < 500 最小派发), S=3 (协议版本 != 2 拒绝与 TaskSpec.Executor 分发 / (task_id,lease_id) 匹配与 Cancel-Pause-Interact 并发安全 / UDS ModeSocket 权限护栏与有界停机), G=0 (纯 Go 进程内 UDS/TCP gRPC 集成测试，零容器依赖) => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在单一交付二进制 `cmd/r42` 内落地隐藏子命令 **`r42 nib-executor`**（共享 `nib` 集群通过薄包装脚本 `exec r42 nib-executor "$@"` 挂载，**严禁在 `cmd/` 下新增第二个主程序目录**），构建完整的 `nib.executor.v1` v2 本地 UDS/TCP gRPC 服务端骨架、四阶段 `ExecutorSchema` 握手与并发安全生命周期控制分发器（真实 `r42.research.v1` 与 `r42.s3_folder.v1` 处理器在分片 `018`–`023` 渐进注入）：
  1. **单一二进制隐藏入口与传输监听（`cmd/r42/main.go`、`internal/nibexec/listen.go`）**：
     - 在 `cmd/r42/main.go` `run(...)` 顶部沿用 `--internal-starlark-worker` 的早派发模式：检测 `len(args) >= 1 && args[0] == "nib-executor"` 时直接委托 `nibexec.Run(ctx, args[1:], stderr)`（不在 `r42 --help` 暴露，不触发 CLI 规划旗标解析）；
     - `nibexec.Run` 使用 `flag.NewFlagSet("nib-executor", flag.ContinueOnError)`（绑定 `flags.SetOutput(stderr)`）解析 `--listen`（默认回退 `os.Getenv("NIB_EXECUTOR_ENDPOINT")`），并独立安装 `signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)`：
       - `unix:///absolute/path.sock`：目录权限 `0o700`，启动前通过 `os.Lstat` 校验已存在路径必须满足 `info.Mode()&os.ModeSocket != 0` 才清理（严禁误删普通文件或符号链接），监听后设 socket 权限 `0o600` 并在退出时清理；
       - `tcp://<host>:<port>`：仅允许 `localhost` 或 `ip.IsLoopback()` 环回地址，拒绝非环回暴露；
     - 注册 `grpcutf8.UnaryServerInterceptor()` / `StreamServerInterceptor()` 与 `grpccontrol.UnaryServerInterceptor()` / `StreamServerInterceptor()`，并在 `ctx.Done()` 时执行有界 `GracefulStop`（超时 `3s` 兜底 `Stop`）。
  2. **`Handshake` 与四阶段 `ExecutorSchema` 声明（`internal/nibexec/schema.go`）**：
     - 实现 `nibexecutorv1.ExecutorPluginServer.Handshake`：严格校验 `req.GetProtocolVersion() == 2`（不匹配返回 `codes.FailedPrecondition`），直接填充 `HandshakeResponse{ProtocolVersion: 2, PluginName: "r42-executor", PluginVersion: ..., SupportedExecutors: []string{"r42.research.v1", "r42.s3_folder.v1"}, Schemas: BuildExecutorSchemas()}`；
     - `BuildExecutorSchemas()` 直接构造 `[]*nibexecutorv1.ExecutorSchema`（`Service: "r42"`）：
       - `Executor: "r42.research.v1"`：`TaskKinds` 含 `Kind: "research"`，声明 4 个 `StageDefinition`（`collection` / `collection_qc` / `research` / `final_qc`，含明确 `Id`/`Label`/`Color`），`TaskCapabilities{Checkpoint: true, Pause: true, Decision: true, LiveQuery: true}`；
       - `Executor: "r42.s3_folder.v1"`：`TaskKinds` 含 `Kind: "s3_folder"`，声明 1 个 `StageDefinition`（`upload`），`TaskCapabilities{Checkpoint: false, Pause: false, Decision: false, LiveQuery: false}`。
  3. **活跃任务表、同步流发射器与 `Execute`/`Cancel`/`Pause`/`Interact` 分发（`internal/nibexec/server.go`）**：
     - 定义可插拔处理器接口 `TaskHandler`（`Execute(ctx context.Context, req *ExecutionRequest, emit *EventEmitter) error`，其中 `ExecutionRequest` 携带 `Task *nibexecutorv1.AssignedTask`、`Spec model.TaskSpec`、`RuntimeEndpoint string` 与 `Pause <-chan struct{}`）与 `InteractHandler`（`Interact(ctx context.Context, req *nibexecutorv1.InteractRequest, stream grpc.ServerStreamingServer[nibexecutorv1.InteractEvent]) error`）；
     - **互斥同步流发射器 `EventEmitter`**：串行化保护 `stream.Send(*nibexecutorv1.ExecuteEvent)`，避免后台心跳 goroutine 与 `TaskHandler` 并发调用非线程安全的 `grpc.ServerStream.Send` 导致数据竞争；`Execute` 在发送终态 `Outcome` 前必先调用 `stopHeartbeat()` 等待心跳协程退出；
     - **并发安全活跃执行表 `active map[string]*activeExecution`**（同时记录 `taskID`、`leaseID`、`cancel`、`pauseCh` 与 `pauseOnce sync.Once`）：
       - `Execute`：校验 `req.GetTask() != nil` 并反序列化 `task.GetSpecJson()` 为 `nib/model.TaskSpec`；`spec.Executor` 为空或不受支持返回 `codes.InvalidArgument`，已声明但未注入处理器返回 `codes.Unimplemented`，同 `task_id` 已在执行中返回 `codes.AlreadyExists`；`defer` 中仅调用 `cancel()` 并从活跃表摘除（**绝不在 `defer` 中 `close(pauseCh)`**，避免与 `Pause` 竞态 panic 或正常退出误触发暂停信号）；
       - `Cancel`：按 `findActive(req.GetTaskId(), req.GetLeaseId())` 同时匹配 `task_id` 与非空 `lease_id`（防陈旧租约误杀新尝试）；命中则触发 `cancel()` 并返回 `&CancelResponse{Accepted: true}, nil`，未命中返回 `&CancelResponse{Accepted: false, Reason: "no active execution"}, nil`；
       - `Pause`：按 `findActive(req.GetTaskId(), req.GetLeaseId())` 匹配；命中则经 `pauseOnce.Do(func() { close(pauseCh) })` 幂等通知协作暂停并返回 `&PauseResponse{Accepted: true}, nil`，未命中返回 `&PauseResponse{Accepted: false, Reason: "no active execution"}, nil`（不返回 `codes.NotFound`）；
       - `Interact`：校验非空 `task_id`、`lease_id`、`method`（缺省返回 `codes.InvalidArgument`）；未命中匹配活跃执行或父执行已结束返回 `codes.FailedPrecondition`；通过 `context.AfterFunc(exec.ctx, cancelInteract)` 将交互流生命周期绑定至父执行上下文并转发 `InteractHandler`。
- **严禁触碰的禁区**：
  - 严禁在 `cmd/` 下创建 `cmd/r42-executor`（必须通过 `cmd/r42` 的 `r42 nib-executor` 隐藏子命令交付）；
  - 严禁导入 `github.com/lonegunmanb/sofa/{internal,cmd,tools,pkg}`（仅允许 `sofa/nib/...`）；
  - 严禁在本片实现真实 Harness 进程拉起、宿主工具、Final QC 或 S3 上传（分属 `018`–`023`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `cmd/r42/main.go` | 在 `run(...)` 顶部新增 `args[0] == "nib-executor"` 隐藏子命令早派发 |
| Create | `internal/nibexec/listen.go` | 环回 TCP / `ModeSocket` UDS 端点校验监听与 `Run` 信号及有界优雅停机 |
| Create | `internal/nibexec/schema.go` | `BuildExecutorSchemas`（`r42.research.v1` 四阶段 + `r42.s3_folder.v1`）与 `Handshake` 响应构造 |
| Create | `internal/nibexec/server.go` | `EventEmitter` 同步心跳流发射器与 `ExecutorPluginServer` 活跃表及四 RPC 分发 |
| Create | `internal/nibexec/server_test.go` | 进程内真实 gRPC 集成测试（`Handshake`、`Execute`/`Cancel`/`Pause`/`Interact`、非环回拒绝与 `goleak` 零泄漏） |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **握手与监听边界测试（`internal/nibexec/server_test.go`）**：
   - `Handshake` 协议版本 `2` 返回 `ProtocolVersion == 2`、`"r42-executor"`、`["r42.research.v1", "r42.s3_folder.v1"]` 与含 4 阶段 + `TaskCapabilities` 的 `Schemas`；传入版本 `1` / `99` 返回 `codes.FailedPrecondition`；
   - `--listen tcp://0.0.0.0:9000` 被非环回护栏显式拒绝；`unix://` 指向普通文件时因 `ModeSocket` 校验失败拒绝删除；`tcp://127.0.0.1:0` 正常监听并在 `ctx` 取消后优雅退出且 `goleak` 零泄漏。
2. **`TestNibExecServer_Adversarial`（5 探针）**：
   - Probe 1：同 `task_id` 并发发起两次 `Execute` → 第二次立即返回 `codes.AlreadyExists` 且不干扰首次执行；同时在首次执行中并发发送事件与心跳，验证 `EventEmitter` 无数据竞争；
   - Probe 2：对运行中任务用错误 `lease_id` 调用 `Pause`/`Cancel` 返回 `Accepted: false`；用正确 `lease_id` 连续调用 3 次 `Pause` 再 `Cancel` → `pauseCh` 仅关闭一次无 panic，`cancel()` 精确终止处理器并清理活跃表；
   - Probe 3：对不存在/已结束的 `task_id` 调用 `Cancel` 与 `Pause` 均返回 `Accepted: false`（`err == nil`）；调用 `Interact` 返回 `codes.FailedPrecondition`；
   - Probe 4：向 `Execute` 传入无效 `SpecJson` 或未知 `spec.Executor`（如 `"sofa.worker.v1"`）→ 返回 `codes.InvalidArgument` 且不污染活跃表；
   - Probe 5：清空环境变量 `t.Setenv("NIB_EXECUTOR_ENDPOINT", "")` 后通过 `cmd/r42` 6 参数 `run(ctx, []string{"nib-executor", "--listen", ""}, stdin, stdout, stderr, rt)` 验证返回非零退出码，且 `r42 --help` 输出中不出现 `nib-executor`。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/nibexec/... ./cmd/r42/...` 全绿且 `goleak` 零泄漏。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`（零 `sofa/internal` 违规导入）。
