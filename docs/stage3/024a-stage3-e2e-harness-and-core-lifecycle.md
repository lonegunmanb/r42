# 分片 024a：Stage 3 E2E 测床导出缝、内存 `RuntimeService` 枢纽与核心生命周期验收（场景 1–3）

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V、VI）与 [docs/architecture-contract.md](../architecture-contract.md)（§3、§4）。
> **所属阶段**：Stage 3（`r42 nib-executor` 数据面 · 第 11 片，由原 `024` 按 `SWU <= 12` 拆分为 `024a` 与 `024b`）
> **前置依赖**：分片 `017`–`023`
> **工作量预算**：`C=3 (internal/nibexec/listen.go 导出 ServerOptions 与 ServeListener 缝 / 进程内真实 gRPC RuntimeServiceServer 枢纽与双 Worker 测床 / 场景 1-3 端到端验收), B=2 (nibexecutorv1 ExecutorPluginClient + RuntimeServiceServer 真实环回 gRPC 边界), L=0 (仅最小扩展 internal/nibexec/listen.go < 500 LOC + 纯新增测试包 internal/nibexec/e2e), S=3 (四阶段全通与 revise_triage 翻转 r42.qc.verdict / 跨 Worker 删旧目录故障切换 / WAITING_HUMAN 检查点交接与双键恢复及 DrainDecisions), G=2 (跨层真实 gRPC E2E 验收与 check-go-quality --full 全门禁) => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在 `internal/nibexec` 暴露可并发测试的环回监听导出缝，构建零外部云服务/容器/公网 LLM 依赖的进程内真实 gRPC E2E 测床，并端到端验收核心 3 大场景（`Interact`、下游物化与 `s3_folder` 场景 4–6 在分片 `024b` 收口）：
  1. **`internal/nibexec` 可测试导出缝（`internal/nibexec/listen.go`）**：
     - 导出 `ServerOptions{SessionOpener research.SessionOpener, S3ServiceFactory s3.ServiceFactory, SecretLookup provider.EnvLookup}`（`SecretResolver` 默认走真实 `RuntimeService.PrepareHostHelper` 通道，不旁路 gRPC 凭据介导）；
     - 导出 `NewGRPCServer(opts ServerOptions) (*grpc.Server, error)` 与 `ServeListener(ctx context.Context, ln net.Listener, opts ServerOptions) error`（供 `internal/nibexec/e2e` 绑定 `net.Listen("tcp", "127.0.0.1:0")` 拿到 OS 分配的随机环回端口并并发拉起多套完全隔离的 `WorkerA`/`WorkerB` 实例，`Run` 内部直接复用 `ServeListener`）。
  2. **进程内真实环回 `RuntimeServiceServer` 枢纽与双 Worker 测床（`internal/nibexec/e2e/runtime_hub_test.go`、`harness_test.go`）**：
     - `runtime_hub_test.go`：实现真实环回 `nibexecutorv1.RuntimeServiceServer` 内存枢纽（完整实现 `Describe`、`SaveCheckpoint`、`PutArtifact`、`GetArtifact`、`EmitEvent`、`DrainDecisions`、`PrepareHostHelper`，校验并记录全部 Blob SHA-256 与控制面事件）；
     - `harness_test.go`：封装 `StartTestWorker(t, hubEndpoint, opts)` 辅助，基于 `net.Listen("tcp", "127.0.0.1:0")` + `nibexec.ServeListener` 拉起独立临时目录与独立随机端口的 `WorkerA`/`WorkerB`，并挂载 `goleak.VerifyTestMain(m)` 全局零泄漏守护。
  3. **核心 3 大端到端验收场景（`internal/nibexec/e2e/lifecycle_acceptance_test.go`，全部 `t.Parallel()` 且完全自包含）**：
     - **场景 1（`Handshake` + 四阶段完整闭环 + `revise_triage` `revise -> pass`）**：
       - 调用 `Handshake(ProtocolVersion=2)` 校验 `SupportedExecutors` 与四阶段 `ExecutorSchema`；
       - 运行 `r42.research.v1`（`phase_mode = "full"`）：`collection`（`r42_set_information_needs` → 采集工具留存结果或 `r42_save_artifact` → `r42_register_artifact` → `r42_collection_checkpoint`）→ `collection_qc`（`r42_collection_qc_verdict` = `sufficient`）→ `research`（`r42_search_artifact` → `r42_capture_quote` → `r42_write_markdown`/`r42_patch_markdown` → 批量机械校验）→ `final_qc`（只读 `r42_qc_expand_quote` + `r42_submit_final_qc` 提交 2 条伪 `blocker` `revise`）；
       - `revise_triage` 经本地 `httptest.NewServer` 将 2 条 `blocker` 全部降级为 `nit`，验证 **`revise -> pass`**、发射唯一权威 `r42.qc.verdict`（`original_decision="revise"`, `triaged_downgrades=2`）且终态 `Outcome.ArtifactRefs` 携带 `Name == "final-workspace"`；
     - **场景 2（跨 Worker `SIGKILL` 等价故障切换）**：
       - `WorkerA` 完成 `collection` + `collection_qc` 并经 `SaveCheckpoint` 落盘后，在 `research` 阶段强制中止并**彻底删除 `WorkerA` 工作区目录**；
       - `WorkerB` 携 `CheckpointSeq`/`CheckpointDigest`/`CheckpointBlobKey` 启动，断言自动拉取校验工作区、重基 `artifact.Registry`（成功 `ReadPage` 与 `QuoteRegistry.Expand`）、跳过前两阶段直接从 `NextPhase = "research"` 完成全流程；
     - **场景 3（`r42_request_decision` + `WAITING_HUMAN` 检查点交接 + 双键恢复 + `DrainDecisions` 纠偏）**：
       - `WorkerA` 在 `research` 调用 `r42_request_decision` → 经 `SaveCheckpoint` 持久化 `PendingDecisionID`、发射脱敏 `r42.decision.requested` 并以 `Status == "WAITING_HUMAN"` 释放槽位；
       - `WorkerB` 携带 `WorkerA` 的 `CheckpointSeq`/`CheckpointDigest`/`CheckpointBlobKey` 恢复：先传入错误 `decision_id` 验证 Fail-Closed 拒收，再传入匹配 `DecisionAnswerJson` + `DrainDecisions` 纠偏消息成功完跑。
- **严禁触碰的禁区**：
  - 严禁依赖真实 Docker/Podman、真实云存储或公网 LLM API；
  - 严禁将 `internal/nibexec/e2e` 加入 `scripts/slow-test-allowlist.txt`（严格 `< 10s`）；
  - 严禁在本片堆砌场景 4–6（留给分片 `024b`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `internal/nibexec/listen.go` | 导出 `ServerOptions`、`NewGRPCServer` 与 `ServeListener`（供随机环回端口并发测床复用） |
| Create | `internal/nibexec/e2e/runtime_hub_test.go` | 进程内真实环回 `RuntimeServiceServer` 枢纽（Blob/Checkpoint/Event/Decision/PrepareHostHelper） |
| Create | `internal/nibexec/e2e/harness_test.go` | `StartTestWorker` 双 Worker 启停辅助与 `goleak.VerifyTestMain` 守护 |
| Create | `internal/nibexec/e2e/lifecycle_acceptance_test.go` | 场景 1–3 全并行自包含 E2E 验收测试 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **场景 1–3 端到端并行验收（`lifecycle_acceptance_test.go`）**：全部场景 `t.Parallel()` 独立端口与临时目录，覆盖 `Handshake` + 四阶段 + `revise_triage` `revise->pass`、跨 Worker 删旧目录故障切换、以及 `WAITING_HUMAN` 检查点交接 + 双键恢复 + `DrainDecisions`。
2. **时延与并发泄漏门禁**：`internal/nibexec/e2e` 总耗时 `< 10s`（零 `slow-test-allowlist.txt`）且 `goleak.VerifyTestMain(m)` 零 goroutine 泄漏。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/nibexec/...` 全绿且 `goleak` 零泄漏。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
