# 分片 009：`EventJournalActor("global")` 有界事件日志与游标围栏规约（Go + TLA+ 模型先行）

> **上位规范**：执行本分片前必须通读 [.specify/memory/constitution.md](../../.specify/memory/constitution.md)（Principle III & V）与 [docs/architecture-contract.md](../architecture-contract.md)（§2.1、§4）。
> **所属阶段**：Stage 1（TLA+ 模型先行：四大控制面 Actor 与四阶段研究状态机 · 第 5 片）
> **前置依赖**：Stage 0（`001`–`004`）
> **工作量预算**：`C=3 (internal/actor/eventjournal/domain 有界环形日志与游标编解码 / contracts/actors/event_journal_spec.go 与 internal/actor/gen/eventjournal 双端生成 / 只读 proofs.lock.json 校验与双负控变异), B=2 (nib/actorspec + nib/actorrt.MemHarness 边界 + tools/specgen/tlcrunner 边界), L=0 (纯新增包，零存量业务包改写), S=3 (EventID 幂等去重与原 seq 返回 / 环形容量与 72h 窗口驱逐锁步清理 dedup / v1:<epoch>:<seq> 游标失配显式 gap 围栏), G=2 (真实 TLC 模型检验 + proofs.lock.json + hookspurity + formallock) => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 本分片唯一目标与禁区

- **唯一目标**：以 TLA+ 模型先行方式定义并生成 `r42` 全局有界控制面事件日志 Actor **`EventJournalActor("global")`**，为 Stage 4 SSE/WS 与 Stage 5 MCP SEP-3415 事件流提供全局严格单调序号、`EventID` 幂等去重、有界环形驱逐与 `JournalEpoch` 断层（`gap`）围栏：
  1. **纯域状态核与 RPC DTO（`internal/actor/eventjournal/domain/`，100% 通过 `tools/hookspurity` `HP001`–`HP005`）**：
     - **根状态、DTO 与游标编解码（`cursor.go`）**：
       - 定义 `Entry{Seq, EventID, Name, RunID, NodeAddr, TimestampUnix, Data}`、`JournalState{JournalEpoch, RingCap, NextSeq, Entries, RecentDedup}`、有限结果枚举 `AppendOutcome`（`AppendNewStored` / `AppendNewEvicted` / `AppendDuplicate`）与 `PruneOutcome`（`PruneNone` / `PruneOneRemaining` / `PruneEmptied`）、常量 `DefaultRingCap = 2048`、`MaxJournalAgeSec = 72 * 3600`、`DefaultMaxEvents = 100`、`MaxPollEvents = 500`、`CursorVersion = "v1"`，以及全部 10 个 RPC DTO（`InitJournalRequest`/`InitJournalAck`、`AppendEventRequest`/`AppendEventResp`、`PruneExpiredRequest`/`PruneExpiredAck`、`BumpEpochRequest`/`BumpEpochAck`、`QueryEventsRequest`/`QueryEventsResp`）；
       - 提供纯函数 `EncodeCursor(epoch uint64, seq uint64) string`（`v1:<epoch>:<seq>`）与 `DecodeCursor(raw string) (CursorParts, error)`（纯字节/字符串分割解析，严禁 `regexp.MustCompile`，满足 `HP003`；非法游标显式返回 `ErrMalformedCursor` 绝不静默回退）；
       - 所有时间戳由调用方在请求中注入（`NowUnix` / `TimestampUnix`），严禁调用 `time.Now()`（`HP004`）；所有结构体模型仅用值接收者或自由函数（`HP005`）；
     - **有界环形追加、幂等去重、TTL 清理与分页查询（`journal.go`）**：
       - `AppendOne(entry, nowUnix)`（供 `EventJournalActor.AppendEvent` 直接调用，且 `AppendBatch` 复用于顺序批量写入，消除单条与批量契约分歧）：若 `EventID` 已在保留窗口的 `RecentDedup` 中，**幂等返回原已分配 `Seq`** 与 `AppendDuplicate`，不递增 `NextSeq` 且不重复写入 `Entries`；否则分配 `NextSeq+1`，若达到 `RingCap` 则驱逐最旧 1 条并返回 `AppendNewEvicted`，未满环则返回 `AppendNewStored`，同时**锁步同步清理 `RecentDedup`**；
       - `PruneOneExpired(nowUnix)`（供 `EventJournalActor.PruneExpired` 单轮调用以与控制面 100% 锁步，且纯域批处理 helper `PruneExpired(nowUnix)` 循环调用之）：检查最旧 1 条是否超过 `MaxJournalAgeSec`（`72h`），未过期或窗口为空返回 `PruneNone`；驱逐后仍有剩余返回 `PruneOneRemaining`；恰好清空返回 `PruneEmptied`，同时锁步清理 `RecentDedup`；
       - `QueryPage(cursor, maxEvents, nowUnix)`：空游标自尾部引导（返回空列表 + 当前尾部游标）；携带 `v1:<epoch>:<seq>` 时，若 `epoch != state.JournalEpoch` 或 `seq + 1 < oldestSeq`（已被驱逐），**必须返回 `Truncated = true` 显式 `gap` 信号**与最新可用游标，绝不静默丢事件；否则按 `min(maxEvents, MaxPollEvents)` 返回严格晚于 `seq` 的连续分页与 `HasMore`。
  2. **形式化规约与双端生成（`contracts/actors/event_journal_spec.go` → `internal/actor/gen/eventjournal` + `verification/tla/generated/EventJournal.{tla,cfg}`）**：
     - 指令头：`//sofa:actor name=EventJournal type=EventJournalActor package=eventjournal domain_type=EventJournalDomain`（标准 Dapr Actor 运行时 `nib/actorrt`，持久化经 `PersistedEnvelope` 单键原子保存）；
     - **跨包类型对齐**：`contracts/actors/event_journal_spec.go` 导入 `ejdomain "github.com/lonegunmanb/r42/internal/actor/eventjournal/domain"` 并在 `//sofa:rpc` 上使用限定 DTO（`req=ejdomain.AppendEventRequest resp=*ejdomain.AppendEventResp` 等）；`internal/actor/gen/eventjournal/logic.go` 声明类型别名 `type EventJournalDomain = ejdomain.JournalState` 与无字段值接收者 `type eventJournalLogic struct{}`，使非限定 `domain_type=EventJournalDomain` 编译零误差；
     - **控制面 O(1) 零泄漏架构（彻底消除 `PersistedEnvelope.Control` 无界增长与控制面/域面驱逐漂移）**：`EventJournalCtrl` **不保存任何随 `EventID` 增长的无界 map**，仅维护 O(1) 有界标量控制投影；去重与完整条目保留窗口归属 `env.Domain`（`ejdomain.JournalState`），`OnAppendEvent` 通过 `nib/specgen` 原生 `outcome := actorspec.Eval[ejdomain.AppendOutcome](dom.AppendEvent(ctrl, req))` 驱动有限结果分支，使控制面与域面在满环驱逐、重复去重与 `PruneExpired`（`72h` TTL）下 100% 锁步一致；
     - **精确有限模型与一一对应 `//tla:bound`**（控制 TLC 状态图 `<= 10k` 态，验证 `< 3s`；**严禁在 `s.Require(...)` 中硬编码任何 TLA+ 上界常量**；全部递增写成 `x = x + 1` 严禁 `x++`）：
       - `//tla:bound MaxRingCap = 2`（匹配 `Ctrl.RingCap` 与 `InitJournalRequest.RingCap`；生产环境传入 `2048`，TLA+ 穷举 `{1, 2}`）
       - `//tla:bound MaxJournalEpoch = 2`（匹配 `Ctrl.JournalEpoch`）
       - `//tla:bound MaxNextSeq = 4`（匹配 `Ctrl.NextSeq`）
       - `//tla:bound MaxOldestSeq = 4`（匹配 `Ctrl.OldestSeq`）
       - `//tla:bound MaxRetainedCount = 3`（匹配 `Ctrl.RetainedCount`，留 `+1` 余量使溢出负控可达）
       - `EventJournalCtrl` 字段（全部整型与布尔零值在 Go 与 TLA+ 中完全对齐）：
         - `JournalEpoch int` (`tla:"kind=Scalar"`，`0` 表示未初始化，`>= 1` 表示已激活)
         - `RingCap int` (`tla:"kind=Scalar"`，在 `InitJournal` 一次性冻结为 `>= 1`)
         - `NextSeq int` (`tla:"kind=Scalar"`，严格单调事件序号)
         - `OldestSeq int` (`tla:"kind=Scalar"`，保留窗口最小序号，`0` 表示当前窗口为空)
         - `RetainedCount int` (`tla:"kind=Scalar"`，当前保留窗口条数)
         - `RingOverflowed bool`（负控检测见证，正常路径恒为 `false`）
         - `WindowInconsistent bool`（负控检测见证，正常路径恒为 `false`）
     - **显式 `//sofa:rpc` 动作清单（写动作显式声明 Go 返回类型并以 `return actorspec.DomainResp[TResp]()` 透传域响应，满足 `[SPEC008]`；`switch` 分支内前置条件一律使用 `s.BranchRequire(...)` 作为 case 首语句以满足 `[SPEC002]`；注意 `specgen` 传给 `logic.*` 的是回合前快照 `prevCtrl`，因此 `logic.InitJournal` 按 `req.RingCap` 置 `dom.JournalEpoch = 1`，`logic.BumpEpoch` 按 `prevCtrl.JournalEpoch + 1` 计算新 epoch）**：
       1. `OnInitJournal` (`//sofa:rpc method=InitJournal req=ejdomain.InitJournalRequest resp=*ejdomain.InitJournalAck`)：`s.Require(ctrl.JournalEpoch == 0 && req.RingCap >= 1)`；设 `ctrl.JournalEpoch = 1`、`ctrl.RingCap = req.RingCap`；调用 `dom.InitJournal(ctrl, req)` 并 `return actorspec.DomainResp[*ejdomain.InitJournalAck]()`；
       2. `OnAppendEvent` (`//sofa:rpc method=AppendEvent req=ejdomain.AppendEventRequest resp=*ejdomain.AppendEventResp`)：`s.Require(ctrl.JournalEpoch >= 1)`；执行 `outcome := actorspec.Eval[ejdomain.AppendOutcome](dom.AppendEvent(ctrl, req))` 并 `switch outcome`：
          - `case ejdomain.AppendNewStored`：`s.BranchRequire(ctrl.RetainedCount < ctrl.RingCap)`；`ctrl.NextSeq = ctrl.NextSeq + 1`；若 `ctrl.RetainedCount == 0` 则设 `ctrl.OldestSeq = ctrl.NextSeq` 与 `ctrl.RetainedCount = 1`，否则设 `ctrl.RetainedCount = ctrl.RetainedCount + 1`；
          - `case ejdomain.AppendNewEvicted`：`s.BranchRequire(ctrl.RetainedCount >= ctrl.RingCap)`；`ctrl.NextSeq = ctrl.NextSeq + 1`；`ctrl.OldestSeq = ctrl.OldestSeq + 1`；
          - `case ejdomain.AppendDuplicate`：不改 `NextSeq`/`OldestSeq`/`RetainedCount`（幂等）；
          后置见证：`if ctrl.RetainedCount > ctrl.RingCap { ctrl.RingOverflowed = true }`；`if (ctrl.RetainedCount == 0) != (ctrl.OldestSeq == 0) { ctrl.WindowInconsistent = true }`；以 `return actorspec.DomainResp[*ejdomain.AppendEventResp]()` 返回原分配或新分配 `Seq` 与游标；
       3. `OnPruneExpired` (`//sofa:rpc method=PruneExpired req=ejdomain.PruneExpiredRequest resp=*ejdomain.PruneExpiredAck`)：`s.Require(ctrl.JournalEpoch >= 1)`；执行 `outcome := actorspec.Eval[ejdomain.PruneOutcome](dom.PruneExpired(ctrl, req))` 并 `switch outcome`：
          - `case ejdomain.PruneNone`：无过期条目，控制态保持不变；
          - `case ejdomain.PruneOneRemaining`：`s.BranchRequire(ctrl.RetainedCount > 1)`；`ctrl.RetainedCount = ctrl.RetainedCount - 1`；`ctrl.OldestSeq = ctrl.OldestSeq + 1`；
          - `case ejdomain.PruneEmptied`：`s.BranchRequire(ctrl.RetainedCount == 1)`；`ctrl.RetainedCount = 0`；`ctrl.OldestSeq = 0`；
          以 `return actorspec.DomainResp[*ejdomain.PruneExpiredAck]()` 返回清理结果；
       4. `OnBumpEpoch` (`//sofa:rpc method=BumpEpoch req=ejdomain.BumpEpochRequest resp=*ejdomain.BumpEpochAck`)：`s.Require(ctrl.JournalEpoch >= 1)`；设 `ctrl.JournalEpoch = ctrl.JournalEpoch + 1`；调用 `dom.BumpEpoch(ctrl, req)` 并 `return actorspec.DomainResp[*ejdomain.BumpEpochAck]()`；
       5. `OnQueryEvents` (`//sofa:rpc method=QueryEvents readonly=true req=ejdomain.QueryEventsRequest resp=*ejdomain.QueryEventsResp`)：体部为单条 `return dom.QueryEvents(ctrl, req)`（因方法名已带 `Query` 前缀，`specgen` 合成只读接口方法 **`QueryEvents`**，而非 `QueryQueryEvents`）。
     - **5 条单状态安全不变量（严格单语句 `return <expr>`，仅使用自然数加法/比较避免 `EXTENDS Naturals` 减法下溢，且在 `ClampMax*` 下天然成立）**：
       - `Inv_RetainedBoundedByRingCap`：`return actorspec.Implies(ctrl.JournalEpoch >= 1, ctrl.RetainedCount <= ctrl.RingCap && !ctrl.RingOverflowed)`；
       - `Inv_OldestNeverExceedsNext`：`return ctrl.OldestSeq <= ctrl.NextSeq`；
       - `Inv_RetainedEmptyIffZeroOldest`：`return (ctrl.RetainedCount == 0) == (ctrl.OldestSeq == 0) && !ctrl.WindowInconsistent`；
       - `Inv_RetainedNeverExceedsNext`：`return ctrl.RetainedCount <= ctrl.NextSeq`；
       - `Inv_EpochRequiresPositiveCap`：`return actorspec.Implies(ctrl.JournalEpoch >= 1, ctrl.RingCap >= 1)`。
     - 使用 `go run ./tools/specgen/cmd/specgen --spec contracts/actors/event_journal_spec.go --go-out internal/actor/gen/eventjournal --tla-out verification/tla/generated --verify --update-lock` 生成产物并更新 `verification/tla/generated/proofs.lock.json`。
  3. **Tier-1 `MemHarness` 与 Tier-3 真实 TLC 正负控测试**：
     - `internal/actor/gen/eventjournal/actor_test.go`（`package eventjournal`）：通过 `nib/actorrt.NewMemHarness()` 验证 `InitJournal(2048)`、`AppendEvent` 返回非空 `*AppendEventResp`（重复 `EventID` 返回原 `Seq`）、满环与 `PruneExpired` 驱逐、`BumpEpoch` 后旧游标返回 `Truncated=true`、经 `reloadedSM := harness.StateManager().SimulateDeactivate()` 挂载新 `*MemStateManager` 重建 Actor 验证持久化重载，以及 `harness.StateManager().FailNextSave = true` 写失败零脏写；
     - `internal/actor/gen/eventjournal/formal_test.go`（`package eventjournal`，`//go:build formal`）：只读校验 `proofs.lock.json`（过 `tools/formallock`）+ 2 个 `t.TempDir()` 变异负控（变异 1：移除 `AppendNewStored` 的 `ctrl.RetainedCount < ctrl.RingCap` 守卫令 `RetainedCount` 超过 `RingCap` 触发 `Inv_RetainedBoundedByRingCap` 违规；变异 2：在 `OnPruneExpired` 清空窗口时漏将 `ctrl.OldestSeq` 归零触发 `Inv_RetainedEmptyIffZeroOldest` 违规；均断言 `err == nil && res.ExitCode != 0`）。
- **严禁触碰的禁区**：
  - 严禁在本片实现 SSE/WS HTTP Handler 或 MCP SEP-3415 推送器（分属 Stage 4 与 Stage 5）；
  - 严禁手改 `internal/actor/gen/eventjournal/*.gen.go` 或 `verification/tla/generated/*`；
  - 严禁触碰存量 v1 代码。

---

## 2. 精确修改文件清单

| 操作 | 相对路径 | 修改范围 |
| :---: | :--- | :--- |
| Create | `internal/actor/eventjournal/domain/cursor.go` | `Entry`、`JournalState`、10 个 RPC DTO、常量与 `v1:<epoch>:<seq>` 纯游标编解码 |
| Create | `internal/actor/eventjournal/domain/journal.go` | `AppendOne`/`AppendBatch` 幂等去重与双向有界驱逐、`PruneExpired` 与 `QueryPage` `gap` 围栏 |
| Create | `internal/actor/eventjournal/domain/journal_test.go` | 纯域单测与 5 探针 `TestEventJournalDomain_Adversarial`（零 `gen/` 反向依赖） |
| Create | `contracts/actors/event_journal_spec.go` | `EventJournalActor` Dapr Actor 规约、5 个 `//sofa:rpc` 动作、`//tla:bound` 与 5 条 `Inv_*` |
| Create | `internal/actor/gen/eventjournal/domain_iface.gen.go` | `tools/specgen` 生成的 `EventJournalDomainLogic` 接口定义（`package eventjournal`，零手改） |
| Create | `internal/actor/gen/eventjournal/event_journal_actor.gen.go` | `tools/specgen` 生成的 `EventJournalActor` Dapr Actor 实现（`package eventjournal`，零手改） |
| Create | `internal/actor/gen/eventjournal/logic.go` | `package eventjournal` 类型别名 `EventJournalDomain` 与无字段值接收者纯适配层（受 `hookspurity` 守护） |
| Create | `internal/actor/gen/eventjournal/actor_test.go` | `package eventjournal` 基于 `MemHarness`、`SimulateDeactivate()` 与 `FailNextSave` 的集成与故障注入探针 |
| Create | `internal/actor/gen/eventjournal/formal_test.go` | `package eventjournal` `//go:build formal` 只读 `proofs.lock.json` 校验 + 2 个变异负控测试 |
| Create | `verification/tla/generated/EventJournal.tla` | `tools/specgen --tla-out` 生成的 TLA+ 规约（零手改） |
| Create | `verification/tla/generated/EventJournal.cfg` | `tools/specgen --tla-out` 生成的 TLC 配置（零手改） |
| Update | `verification/tla/generated/proofs.lock.json` | `tools/specgen --verify --update-lock` 更新的形式化校验锁 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

1. **Tier-1 纯域单测与 `TestEventJournalDomain_Adversarial`（5 探针，位于 `domain/journal_test.go`）**：
   - 覆盖 `EncodeCursor`/`DecodeCursor` 合法与畸形游标、`AppendOne`/`AppendBatch` 重复 `EventID` 返回原 `Seq` 且不涨 `NextSeq`、超过 `RingCap`（生产默认值 `2048` 正常写入超过模型上界 `4` 不被卡死）与超过 `72h` 自动驱逐并锁步清理 `RecentDedup`、`QueryPage` 空游标尾部引导、分页 `HasMore` 与 `Truncated=true` `gap` 围栏；
   - Probe 1：连续写入 `RingCap + 5` 条事件，验证最旧 5 条及其 `RecentDedup` 键被精确清除且保留窗口连续无空洞；
   - Probe 2：同批 `AppendBatch` 内与跨多次 `AppendOne` 重复提交同一 `EventID`，断言均返回原始 `Seq` 且返回 `AppendDuplicate`；
   - Probe 3：`PruneExpired` 推进 `nowUnix` 超过 `72h` 恰好清空全部条目后验证 `Entries`、`RecentDedup` 与 `oldestSeq` 同步归零；
   - Probe 4：跨 `JournalEpoch` 旧游标与落于 `oldestSeq` 之前的被驱逐游标查询，断言返回 `Truncated=true` 绝不静默丢事件；
   - Probe 5：边界输入测试（空 `EventID`、畸形游标 `v2:1:0`/`v1:abc:1`、`maxEvents=0` 与 `maxEvents > MaxPollEvents` 上限钳制）。
2. **Tier-1 `MemHarness` Actor 持久化与故障注入测试（位于 `internal/actor/gen/eventjournal/actor_test.go`）**：
   - 验证 `AppendEvent` 经 `actorspec.DomainResp` 正确返回非空 `*AppendEventResp`；
   - 通过 `reloadedSM := harness.StateManager().SimulateDeactivate()` 挂载新 `*MemStateManager` 重建 `EventJournalActor`，断言 `JournalEpoch`/`NextSeq`/`Entries`/`RecentDedup` 完整保留且 `PersistedEnvelope.Control` 保持 O(1) 体积；
   - 设置 `harness.StateManager().FailNextSave = true` 注入保存失败，验证不暴露未提交的事件或递增序号。
3. **Tier-3 形式化测试**：`go test -tags=formal -count=1 ./internal/actor/gen/eventjournal/...` 验证 `<= 10k` 态、0s 只读锁命中与 2 个负控变异均触发 TLC `err == nil && res.ExitCode != 0`。

---

## 4. 验收门禁

1. `go run ./tools/hookspurity/cmd/hookspurity ./internal/actor/eventjournal/... ./internal/actor/gen/eventjournal/...` 零告警。
2. `go test -tags=formal -count=1 ./internal/actor/gen/eventjournal/...` 正负控全绿。
3. `go run ./scripts/check-go-quality.go --full --all-tla` 全 5 阶段绿灯退出码 `0`。
