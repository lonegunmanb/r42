# 分片 024b：Stage 3 收口验收——只读 `Interact`、下游物化与 `r42.s3_folder.v1` E2E（场景 4–6）

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle I、IV、V、VI）与 [docs/architecture-contract.md](../architecture-contract.md)（§3.2、§4）。
> **所属阶段**：Stage 3（`r42 nib-executor` 数据面 · 第 12 片 / Stage 3 收口片，由原 `024` 拆分）
> **前置依赖**：分片 `021b`、`023`、`024a`
> **工作量预算**：`C=3 (场景 4 纯只读流式 Interact 验收 / 场景 5 自包含上游物化与防递归归档验收 / 场景 6 r42.s3_folder.v1 经 PrepareHostHelper 上传与逆序回滚验收), B=2 (nibexecutorv1 Interact 流式边界 + RuntimeService.PrepareHostHelper-PutArtifact-GetArtifact 边界), L=0 (纯新增测试文件 + 最小补充 024a 内存枢纽 Secret 注入辅助，零生产代码改写), S=4 (Interact 原生 Fork-快照回退-写拦截与父取消零泄漏 / 下游写拒绝与防递归归档 / 4 文件逆序 VersionId 回滚与脱敏 / 双路径临时目录确定性清理), G=2 (跨层真实 gRPC E2E 验收与 Stage 3 check-go-quality --full 全门禁) => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：复用分片 `024a` 的真实环回 gRPC 测床（`StartTestWorker(t, hubEndpoint, nibexec.ServerOptions{SessionOpener, S3ServiceFactory, SecretLookup})` 与 `runtime_hub_test.go` 内存 `RuntimeServiceServer` 枢纽，补充 `RegisterSecrets(map[string]string)` 供 `PrepareHostHelper` 按引用返回凭据），补齐完全自包含、可全并行（`t.Parallel()`）、零 `time.Sleep` 的场景 4–6 验收测试，完成 Stage 3 全量收口：
  1. **场景 4（纯只读流式 `Interact`：`internal/nibexec/e2e/interact_acceptance_test.go`）**：
     - 使用假 `SessionOpener` 中的**确定性通道门控（`researchEntered chan struct{}`、`releaseResearch chan struct{}`、`sidecarStreaming chan struct{}`，严禁 `time.Sleep`）**将主任务稳定停留在 `research` 阶段：
       - `Interact(channel="researcher", method="ask")`：在 `question` 中显式嵌入测试 Secret 明文，断言终态 `InteractEvent.PayloadJson` 携带 `mode == "fork"`、每条事件回显 `InteractionId`；随后调用 `get` 断言返回未加围栏但 Secret 已替换为 `"[redacted]"` 的原始 `question`，再调用 `reset` 后 `get` 返回空轮次；
       - `Interact(channel="qc", method="ask")`：因当前阶段为 `research`（频道不匹配），断言终态 `InteractEvent.PayloadJson` 携带 `mode == "snapshot_fallback"`；
       - **写拦截与零副作用断言**：在侧车假会话内模拟模型调用 `ToolCategoryWrite` 与 `bash`，断言 100% 被 `021b` 只读 `PreToolUseHook` 拒绝，同时校验侧车 `HostTools` 不含 `r42_write_markdown`/`r42_patch_markdown`/`r42_request_decision`，主会话历史与工作区文件字节零变更；
       - **父取消收敛**：在另一条侧车流触发 `sidecarStreaming` 后调用 `ExecutorPluginClient.Cancel`（携带匹配 `task_id`/`lease_id`），断言并发 `Interact` 流立即收到取消终止错误且 `goleak` 零泄漏。
  2. **场景 5（完全自包含下游 `research.*.path` 只读自动物化 + 防递归归档：`internal/nibexec/e2e/dataflow_s3_acceptance_test.go`）**：
     - 在本测试独立的 `RuntimeServiceServer` 枢纽内先跑一个上游 `r42.research.v1`（在工作区写入哨兵文件 `upstream-sentinel.md`），捕获其终态 `Outcome.ArtifactRefs`（`Name == "final-workspace"`，64 位小写 hex `Digest`），绝不依赖场景 1 任何共享状态；
     - 将该 `ArtifactRef` 作为 `UpstreamBlobInputs` 注入同一枢纽上的下游 `r42.research.v1`：
       - 通过假会话在执行期记录物化后的兄弟目录绝对路径，验证下游以 `PurposeEvidence` 成功读取 `upstream-sentinel.md`、调用 `r42_write_markdown`/`r42_patch_markdown` 修改该上游 artifact 被拒绝；
       - 下游完成后从枢纽拉取下游的 `final-workspace` Blob 并遍历其 `tar.gz` 全部条目，断言**不存在 `upstream-sentinel.md` 或 `.r42-upstreams/`**（防递归归档），且先前捕获的兄弟临时物化目录返回 `os.ErrNotExist`（已彻底清理）。
  3. **场景 6（`r42.s3_folder.v1` 经真实 `PrepareHostHelper` 流式发布与逆序版本回滚：`internal/nibexec/e2e/dataflow_s3_acceptance_test.go`）**：
     - 向独立枢纽注册 S3 凭据（`hub.RegisterSecrets`），经真实 `RuntimeService.PrepareHostHelper` 通道介导解析 `AccessKeyRef`/`SecretKeyRef`，仅通过 `ServerOptions.S3ServiceFactory` 注入假 S3 客户端，并将任务工作区限定在测试专属 `t.TempDir()` 下以便断言暂存目录零残留；
     - 预置确定性字典序 4 文件上游归档（`a.md`、`b.md`、`c.md`、`d.md`）：
       - **正常路径**：全部 4 文件上传成功，从枢纽拉取终态 `Outcome.ArtifactRefs`（`Name == "s3_folder_result"`），校验 64 位小写 hex `Digest` 与 JSON `{bucket, prefix, object_count: 4}`，并验证临时暂存目录已清理；
       - **失败回滚路径**：假 S3 桶开启 `Versioning = Enabled`，对 `a.md` 返回 `v1`、`b.md` 返回 `v2`，在 `c.md` 确定性失败并在错误文本中夹带原始 `secret_access_key` → 断言 `s3.RollbackUploaded` 按严格逆序删除 `(b.md, v2)` → `(a.md, v1)`，返回错误中原始密钥已被 `nib/redact` 替换为 `"[redacted]"`，且临时暂存目录已清理。
- **严禁触碰的禁区**：
  - 严禁在场景 5 与场景 1 之间共享任何测试状态，严禁使用 `time.Sleep` 做并发同步；
  - 严禁依赖真实 Docker/Podman、真实云存储或公网 LLM API；
  - 严禁将 `internal/nibexec/e2e` 加入 `scripts/slow-test-allowlist.txt`（全部 6 场景合计 `< 10s`）。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Modify | `internal/nibexec/e2e/runtime_hub_test.go` | 为内存 `RuntimeServiceServer` 补充 `RegisterSecrets` 辅助以支撑 `PrepareHostHelper` 凭据介导 |
| Create | `internal/nibexec/e2e/interact_acceptance_test.go` | 场景 4（只读流式 `Interact`：`Fork`/快照回退、写拦截、脱敏 `get` 与 `Cancel` 取消收敛） |
| Create | `internal/nibexec/e2e/dataflow_s3_acceptance_test.go` | 场景 5（自包含上游物化与防递归归档）与场景 6（`r42.s3_folder.v1` 正常上传与逆序 `VersionId` 回滚） |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **`TestE2E_InteractReadOnlyAndCancel`（`interact_acceptance_test.go`，`t.Parallel()`）**：通道门控同步验证 `mode == "fork"` / `"snapshot_fallback"`、`InteractionId` 回显、嵌入 Secret 的 `get` 脱敏与 `reset`、`ToolCategoryWrite`/`bash` 拦截、以及 `Cancel` RPC 触发并发流立即中止。
2. **`TestE2E_UpstreamMaterializeAndAntiRecursion`（`dataflow_s3_acceptance_test.go`，`t.Parallel()`）**：自包含上游→下游验证 `upstream-sentinel.md` 只读可读/禁写、下游 `final-workspace` tar 遍历不含上游哨兵文件、退出后兄弟物化目录 `os.ErrNotExist`。
3. **`TestE2E_S3FolderUploadAndVersionedRollback`（`dataflow_s3_acceptance_test.go`，`t.Parallel()`）**：经真实 `PrepareHostHelper` 验证 4 文件正常上传与 `s3_folder_result` Blob 校验，以及第 3 文件失败触发 `(b.md, v2) -> (a.md, v1)` 逆序版本删除、`"[redacted]"` 脱敏与双路径暂存目录清理。
4. **Stage 3 全量收口验证**：`internal/nibexec/e2e` 全 6 场景总耗时 `< 10s`（零 `slow-test-allowlist.txt`）且 `goleak.VerifyTestMain(m)` 零泄漏。

---

## 4. 验收门禁

1. `go test -count=1 ./internal/nibexec/...` 全绿（全 6 场景 `< 10s` 且 `goleak` 零泄漏）。
2. `go run ./scripts/check-go-quality.go --full` 全 5 阶段绿灯退出码 `0`（Stage 3 全部 12 个分片 `017`–`024b` 完整闭环，可正式进入 Stage 4）。
