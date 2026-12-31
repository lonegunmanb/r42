# 分片 023：终态工作区归档、下游 `research.*.path` 只读物化与 `r42.s3_folder.v1` 执行器

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V）与 [docs/architecture-contract.md](../architecture-contract.md)（§3.2）。
> **所属阶段**：Stage 3（`r42 nib-executor` 数据面：Harness v2、宿主工具、只读 Final QC + Triage、检查点与 S3 · 第 10 片）
> **前置依赖**：分片 `017`、`018`、`019b`、`022`
> **工作量预算**：`C=3 (Research 完成归档至 BlobStore 并写入 Outcome.ArtifactRefs / 下游工作区外隔离只读物化与清理句柄 / r42.s3_folder.v1 执行器复用 internal/s3 上传与逆序版本回滚), B=3 (nibexecutorv1 RuntimeService PutArtifact-GetArtifact-PrepareHostHelper 与 Outcome.ArtifactRefs + internal/s3 公开 API + internal/nibexec.TaskHandler 边界), L=0 (纯新增 internal/nibexec/materialize 与 internal/nibexec/s3folder 包 + 最小扩展 runner.go/listen.go，零改写存量 internal/s3), S=4 (上游归档 SHA-256 校验与工作区外防递归只读物化 / s3_folder 部分失败触发 v1 逆序版本回滚 / 宿主介导 SecretRef 零明文入 AssignedTask 与错误脱敏 / 临时目录确定性清理与取消响应), G=0 (纯 Go 内存假 RuntimeService 与假 s3.Client 集成测试，零真实云存储依赖) => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：打通 `r42` 分布式 DAG 节点间产物跨机传递与云端发布闭环——复用分片 `022` 的 `checkpoint` 确定性归档与流式传输原语和存量 `internal/s3` 上传/回滚引擎，实现研究节点完成自动归档、下游 `research.*.path` 零人工配置只读物化以及 `r42.s3_folder.v1` 执行器：
  1. **终态工作区归档与工作区外只读自动物化（`internal/nibexec/materialize/upstream.go`、`internal/nibexec/research/runner.go`）**：
     - **上游完成自动归档（`runner.go`）**：当 `ResearchExecutor` 达到 `COMPLETE` 终态时，调用分片 `022` 的 `PackWorkspaceTarGz` + `UploadBlobFile` 将最终工作区上传至 `r42/<task_id>/final-workspace.tar.gz`，并将 **`&nibexecutorv1.ArtifactRef{Name: "final-workspace", BlobKey: key, Digest: sha256Hex, SizeBytes: size}`**（`Digest` 统一冻结为 64 位小写十六进制 SHA-256，与 `ExpectedSha256` 严格一致）写入终态 `nibexecutorv1.Outcome.ArtifactRefs`；
     - **下游工作区外只读自动物化（`upstream.go`）**：`MaterializeUpstreams(ctx, rtClient, upstreams []UpstreamBlobInput, parentTempDir string) (paths map[string]string, cleanup func() error, err error)`（`UpstreamBlobInput{UpstreamAddr, BlobKey, ExpectedSHA256, LogicalPath}`）：
       - 拒绝重复 `UpstreamAddr`；为每个上游在**独立于下游 `workDir` 之外的兄弟临时目录** `<parentTempDir>/upstreams/<sha256_16hex(UpstreamAddr)>/` 下执行 `checkpoint.DownloadBlobToFile` + `checkpoint.UnpackVerifiedTarGz`（彻底杜绝下游完成时将上游目录递归二次打包进 `final-workspace.tar.gz`）；
       - 返回 `LogicalPath -> localReadOnlyDir` 与必调 `cleanup` 句柄（`runner.go` 经 `defer cleanup()` 确保无论成败彻底清理），下游 `ResearchExecutor` 仅以 `artifact.PurposeEvidence` 只读注册（绝不赋予 `PurposeOutput` 写权限）。
  2. **`r42.s3_folder.v1` 分布式执行器（`internal/nibexec/s3folder/executor.go`）**：
     - 实现 `nibexec.TaskHandler`（注册于 `"r42.s3_folder.v1"`，补齐分片 `017` `HandshakeResponse.SupportedExecutors` / `Schemas` 对应的真实处理器），从分片 `017` `ExecutionRequest.Spec.Payload`（由 `ExecuteRequest.Task.SpecJson` 解码而来）解析 `S3FolderTaskPayload`（含 `MaterializedS3Folder{Provider s3spec.ProviderConfig, Bucket, Source, Prefix, Exclude, Retry s3spec.RetryOverride, UpstreamBlobKey, UpstreamSHA256}`）：
       1. 创建任务专属临时目录（`defer os.RemoveAll`），调用 `checkpoint.DownloadBlobToFile` + `checkpoint.UnpackVerifiedTarGz` 拉取并校验上游工作区归档（`stagingDir` 即解包根，若配置相对子路径则严格限制在 `stagingDir` 内拒绝 `..` 穿越；`payload.Source` 作为逻辑来源标识传给 `s3.UploadFailure`）；
       2. 直接复用真实导出函数 **`s3spec.ListSourceFiles(uploadRoot, payload.Exclude)`** 枚举待上传 `[]s3spec.SourceFile`；
       3. **遵守 `nib.executor.v1` 零明文边界的凭据介导**：`AssignedTask` 绝不携带明文 S3 密钥；通过可注入宿主介导接口 `SecretResolver`（生产实现经 `RuntimeService.PrepareHostHelper` 宿主受控通道解析 `Provider.AccessKeyRef`/`SecretKeyRef`/`SessionTokenRef`，默认拒绝非空明文 `AccessKey`/`SecretKey`）构造 `s3.EnvLookup`，再调用 `s3.NewClient(payload.Provider, lookup, serviceFactory)`；
       4. 通过 **`s3.MergeRetry(s3.DefaultRetryPolicy(), payload.Retry)`** 合成 `s3.RetryPolicy`，依次调用 `s3.BucketVersioningStatus` → `s3.UploadFiles`；
       5. **失败逆序版本回滚与脱敏**：若 `UploadFiles` 返回错误，当 `ctx.Err() == nil` 时立即调用 `s3.RollbackUploaded(ctx, client, bucket, versioning, uploaded, retryPolicy)`（若因父 `ctx` 取消中止则立即响应取消不阻塞）；提取失败对象键 `failedKey`（`len(uploaded) < len(files)` 时由 `s3.ObjectKey(prefix, files[len(uploaded)].RelativePath)` 计算），构造 `s3.UploadFailure(payload.Source, bucket, prefix, failedKey, primaryErr, cleanupErr)` 并经 `nib/redact` 脱敏返回；
       6. **终态结果产物上报**：因 `nibexecutorv1.Outcome` 仅含 `Status`/`OutcomeDigest`/`ArtifactRefs`/`FinishedAtUnixNano`，将规范化结果 JSON `{bucket, prefix, root, object_count}` 经 `RuntimeService.PutArtifact` 上传为 `r42/<task_id>/s3-folder-result.json`，并作为 `&nibexecutorv1.ArtifactRef{Name: "s3_folder_result", BlobKey, Digest, SizeBytes}` 附着于终态 `Outcome.ArtifactRefs`；
     - 在 `internal/nibexec/listen.go` 注册 `"r42.s3_folder.v1"` 真实处理器（与分片 `017` `Handshake` 声明闭环）。
- **严禁触碰的禁区**：
  - 严禁修改存量 `internal/s3` 内部逻辑（100% 复用既有公开 API）；
  - 严禁在 `AssignedTask` 传递明文 S3 密钥或依赖 Worker 本地路径读取上游文件；
  - 严禁将上游物化目录放入下游 `workDir` 内导致递归二次归档；
  - 严禁在本片实现真实 `nib` Server + Worker 跨进程 E2E（留给 Stage 3 收口分片 `024`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/nibexec/materialize/upstream.go` | 工作区外下游 `research.*.path` 只读自动物化（16 位哈希隔离与 `cleanup` 句柄） |
| Create | `internal/nibexec/materialize/upstream_test.go` | 覆盖多上游隔离、SHA-256 篡改拒收、重复地址拒收与只读 `PurposeEvidence` 单测 |
| Create | `internal/nibexec/s3folder/executor.go` | `r42.s3_folder.v1` 执行器（`ListSourceFiles`、`MergeRetry`、宿主 `SecretResolver`、上传与回滚、`s3_folder_result` 产物） |
| Create | `internal/nibexec/s3folder/executor_test.go` | 覆盖正常上传、排除规则、逆序版本回滚、凭据脱敏与 5 探针对抗测试 |
| Modify | `internal/nibexec/research/runner.go` | 启动前接入工作区外 `MaterializeUpstreams`（`defer cleanup()`），终态 `COMPLETE` 上传 `final-workspace` 至 `Outcome.ArtifactRefs` |
| Modify | `internal/nibexec/research/runner_test.go` | 补充 `COMPLETE` 自动归档写入 `Outcome.ArtifactRefs`（校验 `Name`/`BlobKey`/`Digest`）与下游不递归二次打包测试 |
| Modify | `internal/nibexec/listen.go` | 注册 `"r42.s3_folder.v1"` 处理器（保留测试注入 `s3.ServiceFactory` 与 `SecretResolver` 选项） |
| Modify | `internal/nibexec/server_test.go` | 验证 `Handshake` 声明 `"r42.s3_folder.v1"` + `ExecutorSchema` 且 `Execute` 不再返回 `codes.Unimplemented` |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **上游物化与 `r42.s3_folder.v1` 单测（`upstream_test.go`、`executor_test.go`、`runner_test.go`）**：
   - 上游 `ResearchExecutor` `COMPLETE` 自动上传 `r42/<task_id>/final-workspace.tar.gz` 并在 `Outcome.ArtifactRefs` 返回 `Name == "final-workspace"` 与 64 位小写 hex `Digest`；
   - 下游 `MaterializeUpstreams` 解包至 `workDir` 之外，下游 `COMPLETE` 打包的 `final-workspace.tar.gz` 不包含上游物化目录；
   - `r42.s3_folder.v1` 经假 `s3.ServiceFactory` + `s3spec.ListSourceFiles` + `s3.MergeRetry` 完成多文件上传，终态 `Outcome.ArtifactRefs` 携带 `Name == "s3_folder_result"` 规范 JSON 产物且临时目录已清理。
2. **`TestS3FolderAndMaterialize_Adversarial`（5 探针）**：
   - Probe 1：`s3_folder` 上传 4 个文件在第 3 个失败且桶开启 `Versioning = Enabled` → 验证 `s3.RollbackUploaded` 按严格逆序（第 2 个 → 第 1 个）携带精确 `VersionId` 删除已上传对象，且返回经 `s3.UploadFailure` 包装的错误；
   - Probe 2：`s3_folder` 收到上游 `GetArtifact` 流被篡改 1 字节 → SHA-256 校验失败立即中止，**零次调用 `PutObjectWithContext` 与 `CreateMultipartUploadWithContext`**；
   - Probe 3：`s3.Client` 报错中夹带 S3 `secret_access_key` 明文 → 经 `nib/redact` 脱敏为 `"[redacted]"` 后再返回；
   - Probe 4：任务执行期间取消 `ctx` → 上传及时响应 `ctx.Err()` 中止且临时目录被 `defer os.RemoveAll` 彻底删除（`goleak` 零泄漏）；
   - Probe 5：两个不同上游节点拥有同名文件 `report.md` → `MaterializeUpstreams` 按 16 位 `UpstreamAddr` 哈希隔离到不同只读目录互不覆盖；重复 `UpstreamAddr` 显式报错。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/nibexec/... ./internal/s3/...` 全绿且 `goleak` 零泄漏。
2. `go run ./scripts/check-go-quality.go --full` 全绿退出码 `0`。
