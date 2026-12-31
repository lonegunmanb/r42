# 分片 022：阶段交接 `BlobStore` 检查点、SHA-256 校验与跨 Worker 故障切换

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V）与 [docs/architecture-contract.md](../architecture-contract.md)（§3.2）。
> **所属阶段**：Stage 3（`r42 nib-executor` 数据面：Harness v2、宿主工具、只读 Final QC + Triage、检查点与 S3 · 第 9 片）
> **前置依赖**：分片 `005`、`018`、`019b`、`021a`
> **工作量预算**：`C=3 (确定性工作区 tar.gz 打包与暂存校验安全解包 / 32 KiB 分块流式 PutArtifact-GetArtifact 传输 / 阶段交接 PhaseCheckpoint 两步提交、artifact.Snapshot 相对路径重基与跨 Worker 续跑), B=2 (nibexecutorv1 RuntimeService SaveCheckpoint-PutArtifact-GetArtifact 与 AssignedTask CheckpointSeq/Digest/BlobKey 边界 + internal/nibexec/research.ResearchExecutor 边界), L=0 (纯新增 internal/nibexec/checkpoint 包 + 最小扩展 runner.go，零改写存量 v1 internal/checkpoint 或 internal/coordinator), S=5 (先传 Blob 后 SaveCheckpoint 顺序与单调 Seq / 暂存校验 SHA-256 保证失配零落盘与炸弹拦截 / 跨 Worker artifact.Snapshot 绝对路径重基与 .r42-artifacts 保留 / QCLedger 与 ResearchPhaseGate 全量状态还原 / PendingDecisionID 缺失或失配 Fail-Closed), G=0 (纯 Go 内存假 RuntimeService 故障切换集成测试，零真实容器/云存储依赖) => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：在新建包 **`internal/nibexec/checkpoint/`** 中落地 `r42.research.v1` 的阶段交接级跨 Worker 持久化检查点机制（经 `nibexecutorv1.RuntimeService` `PutArtifact`/`GetArtifact`/`SaveCheckpoint` 写入 `nib` 托管存储，零直接凭据或本地路径依赖），实现任意 Worker 遭遇 `SIGKILL` / 抢占后在另一台全新目录的 Worker 上从精确 `NextPhase` 无损续跑：
  1. **确定性工作区归档与暂存校验安全解包（`internal/nibexec/checkpoint/archive.go`）**：
     - `PackWorkspaceTarGz(workspaceDir string, outArchivePath string) (sha256Hex string, sizeBytes int64, err error)`（`outArchivePath` 位于 `workspaceDir` 之外并由调用方负责 `defer os.Remove`）：
       - 固定全部 `gzip`/`tar` 头确保字节级确定性：`gw.Header.ModTime = time.Time{}`、`gw.Header.OS = 255`、`tar.FormatUSTAR`（超长路径回退 `FormatPAX`）、零化 `ModTime`/`AccessTime`/`ChangeTime`、`Uid/Gid = 0`、`Uname/Gname = ""`、权限归一化 `0644`/`0755`、POSIX 相对路径字典序；
       - **显式保留 `.r42-artifacts/`**（含 `RegisterRetainedEvidence` 的 `tool-*.md`），显式排除 `.git/`、`*.r42vars`、`*.auto.r42vars`、`*.tmp`、`*.part` 与全部符号链接；
     - `UnpackVerifiedTarGz(archivePath string, expectedSHA256 string, dstWorkspaceDir string) error`：
       - 先校验本地暂存 `.tar.gz` 文件的 SHA-256 == `expectedSHA256`（**失配立即报错且目标目录零文件落盘**）；再解包至同父目录临时暂存目录，严格拦截 `..` 路径穿越、绝对路径、符号链接/硬链接、重复条目与超 `MaxArchiveBytes = 512 MiB` / `MaxEntries = 20000` 炸弹，全量通过后原子移入 `dstWorkspaceDir`。
  2. **32 KiB 分块流式 `PutArtifact`/`GetArtifact` 传输（`internal/nibexec/checkpoint/transfer.go`）**：
     - 严格匹配 `nibexecutorv1.RuntimeServiceClient` 真实协议（`RuntimeService` 已绑定单次执行宿主端点，`PutArtifactRequest`/`GetArtifactRequest`/`SaveCheckpointRequest` 无 `task_id`/`lease_id` 字段）：
       - **确定性 Blob Key 命名**：工作区归档 `r42/<task_id>/workspace-seq-<seq>.tar.gz`，检查点元数据 `r42/<task_id>/checkpoint-seq-<seq>.json`；
       - `UploadBlobFile(ctx, rtClient, blobKey, filePath, expectedSHA256, sizeBytes)`：调用 `rtClient.PutArtifact(ctx)`，首帧发送 `PutArtifactRequest{Key: blobKey, ExpectedSha256: expectedSHA256, SizeBytes: sizeBytes}`，后续按 `32 KiB` 分块发送 `Chunk` 帧，收包后断言 `resp.GetSha256() == expectedSHA256 && resp.GetSizeBytes() == sizeBytes`；
       - `DownloadBlobToFile(ctx, rtClient, blobKey, expectedSHA256, maxBytes, dstTempFile)`：调用 `rtClient.GetArtifact(ctx, &GetArtifactRequest{Key: blobKey, ExpectedSha256: expectedSHA256})`，处理 `GetArtifactResponse` oneof（收到 `Meta` 帧时即刻拦截 `Meta.SizeBytes > maxBytes`；累加 `Chunk` 帧写入受 `maxBytes` 限制的临时文件并实时计算 SHA-256，校验通过才返回）。
  3. **阶段交接 `PhaseCheckpoint`、路径重基与跨 Worker 续跑（`internal/nibexec/checkpoint/handoff.go`、`internal/nibexec/research/runner.go`）**：
     - 冻结 `PhaseCheckpoint`（覆盖 `architecture-contract.md` §3.2 全部持久态）：
       - `FormatVersion: 1`、`CompletedPhase`、`NextPhase`、`CollectionRounds`、`CollectionBatchCount`、`CheckpointPending`、`FinalQCRounds`、`RepairAttempts`、`WorkspaceBlobKey`、`WorkspaceSHA256`、`PendingDecisionID`、`LastFeedback`、`QCLedgerSnapshot json.RawMessage`、`QuoteRegistrySnapshot json.RawMessage`、`ArtifactSnapshotEntries []RelArtifactSnapshotEntry`；
     - **跨 Worker `artifact.Snapshot` 路径重基（解决 Worker A 绝对路径在 Worker B `ENOENT` 问题）**：
       - 保存时将 `artifact.Registry.SnapshotWorkspace(workspaceDir)` 中每条 `SnapshotEntry` 的 `Record.Path`、`Workspace`、`DirectoryRoot` 规范化为相对于 `workspaceDir` 的 POSIX 相对路径（拒绝越出 `workspaceDir` 或含 `..` 的路径）；
       - 恢复时先用 `dstWorkspaceDir` 重基回新 Worker 的绝对路径，再调用 `artifact.Registry.Restore(...)` 与 `evidence.QuoteRegistry.Restore(...)`；
     - **两步提交顺序与单调 `Seq`**：
       1. 先 `PackWorkspaceTarGz` + `UploadBlobFile` 上传工作区归档至 `workspace-seq-<nextSeq>.tar.gz`；
       2. 再序列化 `PhaseCheckpoint` JSON 计算 `cpSHA256`，调用 `rtClient.SaveCheckpoint(ctx, &SaveCheckpointRequest{Seq: nextSeq, OutcomeDigest: cpSHA256, BlobKey: cpBlobKey, Data: cpBytes, SavedAtUnixNano: ...})` 并校验 `resp.GetSeq() == nextSeq`（`PutArtifact` 失败绝不调用 `SaveCheckpoint`）；
     - **4 类确定性落盘点**：(1) `Collection` `batch = 10` 或结束进入 `Collection QC`；(2) `Collection QC` 产出 `sufficient`/`needs_more`；(3) `Closed Research` 提交进入 `Final QC`；(4) `Final QC`（经 `revise_triage` 后）`revise` 回炉（携未决 `QCLedgerSnapshot`）以及 `OutcomeWaitingHuman`/`OutcomePaused` 暂停释放槽位前；
     - **跨 Worker 恢复流程（`runner.go`）**：当 `task.GetCheckpointSeq() > 0 && task.GetCheckpointBlobKey() != ""` 时，先经 `DownloadBlobToFile` 拉取 `CheckpointBlobKey` 并校验 `task.GetCheckpointDigest()`，解码 `PhaseCheckpoint` 并以 `seq = task.GetCheckpointSeq()` 初始化单调计数器，调用 `DownloadBlobToFile` + `UnpackVerifiedTarGz` 还原工作区，重基恢复 `artifact.Registry`/`QuoteRegistry`/`ResearchPhaseGateActor`/`QCLedger`；若 `cp.PendingDecisionID != ""`，经 `021a` `DecisionAnswer` 解码校验 `task.GetDecisionAnswerJson()` 的 `decision_id == cp.PendingDecisionID`（缺失或失配 Fail-Closed 报错），最后直接从 `cp.NextPhase` 续跑。
- **严禁触碰的禁区**：
  - 严禁假造不存在的 `AssignedTask.CheckpointJson` 字段（必须经 `CheckpointSeq`/`CheckpointDigest`/`CheckpointBlobKey` + `GetArtifact` 拉取）；
  - 严禁在 `r42 nib-executor` 内直接配置 S3/OSS/MinIO 凭据写检查点；
  - 严禁在本片实现下游 `research.*.path` 只读物化或 `r42.s3_folder.v1` 执行器（留给分片 `023`）；
  - 严禁修改存量 v1 `internal/checkpoint` 或 `internal/coordinator` 包。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/nibexec/checkpoint/archive.go` | 确定性工作区 `tar.gz` 打包（保留 `.r42-artifacts/`）与暂存 SHA-256 有界安全解包 |
| Create | `internal/nibexec/checkpoint/transfer.go` | 32 KiB 分块流式 `PutArtifact`/`GetArtifact`（`Meta`+`Chunk` oneof）与 SHA-256 校验 |
| Create | `internal/nibexec/checkpoint/handoff.go` | `PhaseCheckpoint` 两步提交、`artifact.Snapshot` 相对路径重基与 `SaveCheckpoint`/恢复加载 |
| Create | `internal/nibexec/checkpoint/checkpoint_test.go` | 覆盖跨 Worker 删旧目录 `ReadPage`/`Expand`、四交接点落盘与 5 探针对抗测试 |
| Modify | `internal/nibexec/research/runner.go` | 接入启动期 `CheckpointSeq/Digest/BlobKey` 还原/`NextPhase` 续跑与四交接点落盘 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **跨 Worker 故障切换与路径重基单测（`internal/nibexec/checkpoint/checkpoint_test.go`）**：
   - 模拟 Worker A 完成 `Collection`（含 `.r42-artifacts/tool-*.md` 与 `QuoteRegistry`）+ `Collection QC` 后遭遇中断，**彻底删除 Worker A 工作区目录**，将 `CheckpointSeq`/`CheckpointDigest`/`CheckpointBlobKey` 交给全新目录的 Worker B → 验证 Worker B 拉取并校验检查点与工作区归档、重基 `artifact.Registry` 后成功执行 **`artifact.Registry.ReadPage`** 与 **`QuoteRegistry.Expand`**，跳过前两阶段从 `NextPhase = "research"` 完跑全流程；
   - 模拟 `Final QC` `revise` 持久化 `QCLedgerSnapshot` 及 `OutcomeWaitingHuman` 持久化 `PendingDecisionID`，验证 Worker B 完整还原并在 `DecisionAnswerJson` 缺失/失配时 Fail-Closed 报错。
2. **`TestPhaseCheckpoint_Adversarial`（5 探针）**：
   - Probe 1：篡改假 `GetArtifact` 流中的 1 字节 → 暂存文件 SHA-256 校验失败立即报错，且 `dstWorkspaceDir` **零文件落盘**；
   - Probe 2：构造含 `../escape.md`、绝对路径、重复条目或符号链接的恶意归档 → 暂存解包拦截且 `dstWorkspaceDir` 零落盘；
   - Probe 3：`GetArtifact` `Meta.SizeBytes > MaxArchiveBytes` 或超 `MaxEntries` 炸弹 → 在流读取前/解包前有界拦截不 OOM；
   - Probe 4：`PutArtifact` 失败时断言**绝不调用 `SaveCheckpoint`**（单调 `Seq` 与旧检查点完好）；
   - Probe 5：工作区含符号链接与 `secrets.r42vars` 时被排除且 `.r42-artifacts/` 保留，相同目录两次打包 SHA-256 字节级完全一致（`goleak` 零泄漏）。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/nibexec/...` 全绿且 `goleak` 零泄漏。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
