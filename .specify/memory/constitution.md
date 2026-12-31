# r42 Constitution

## Core Principles

### I. Spec-First Delivery & Surgical Micro-Slicing (NON-NEGOTIABLE)

Every subsystem, HCL schema change, Actor protocol, executor boundary, and API surface in `r42` v2.0.0+ MUST be specified and approved through the Spec Kit workflow (`spec.md` -> `plan.md` -> `tasks.md`) before production code is written.

- **Investigate Before Specifying**: Contributors MUST inspect actual upstream source and capabilities (`github.com/lonegunmanb/golden`, `github.com/dapr/go-sdk`, `github.com/lonegunmanb/sofa/nib/...`, and existing `r42` v1.0.0 packages) first. Capabilities natively provided by `golden` (block registration/decoding, `variable`/`locals`, `for_each`, `depends_on`, `precondition`, `dynamic`, sensitivity marks, and DAG construction) MUST NOT be re-implemented or wrapped in redundant ad-hoc evaluators.
- **Micro-Slice Budget & Independent Design Review**: Every feature slice (`docs/stage*/###-*.md` and `specs/<###-feature>/`) MUST remain single-purpose, independently verifiable, and bounded to `SWU <= 12` (`.agents/skills/slice-sizing/SKILL.md`). Every slice design blueprint MUST pass independent adversarial review before advancing to the next slice or entering implementation.

### II. Strict Test-Driven Development & Adversarial Verification (NON-NEGOTIABLE)

All production Go code MUST follow the Red-Green-Refactor cycle. Notwithstanding generic template defaults, failing test tasks MUST precede implementation tasks in every `tasks.md`:

- **Red**: Write automated behavioral tests (`stretchr/testify`, `goleak` for concurrent/long-running paths) derived directly from `spec.md` acceptance criteria first, and verify that they fail for the expected reason.
- **Green**: Write the minimal production code required to turn the failing tests green without introducing untested capabilities.
- **Refactor**: Clean up naming, duplication, and boundaries while keeping all tests green.
- **Adversarial & Independent Code Review**: Non-trivial stateful boundaries MUST include mechanical 5-probe adversarial suites (`.agents/skills/adversarial-testing/SKILL.md`) and pass independent read-only `code-reviewer` sub-agent review (`AGENTS.md` §2) before opening or merging a PR.

### III. Model-First Short-Turn Dapr Actors & TLA+ Formal Verification (NON-NEGOTIABLE)

All distributed orchestration, secret/variable governance, run progression, dynamic-task materialization, epoch/lease fencing, durable outbox relay, cursor event journaling, and 4-phase research state transitions MUST be authored model-first and implemented as short-turn Dapr Actors (`< 10ms` fast intake, single-key atomic `PersistedEnvelope`, write-ahead durable Reminder registration, zero raw Actor-mutating goroutines, and zero blocking LLM/tool execution inside Actor turns).

- **Model-First Dual Compilation (`specgen`)**: Every Actor control protocol (`ConfigActor`, `OperatorActor`, `RunActor`, `EventJournalActor`), cross-Actor composition (`Operator × Run`, `Run × nib TaskActor`), and the in-memory `ResearchPhaseGate` (`nib/turnrt`) MUST be authored in `contracts/actors/*_spec.go` before business wiring, dual-compiled via `tools/specgen` (wrapping `nib/specgen` + `nib/tlcrunner`) into reflection-free Go (`*.gen.go`) and standard TLA+ (`verification/tla/generated/*.{tla,cfg}`), and exhaustively checked by TLC before merge.
- **Zero Hand-Edits & Lock Caching**: Generated `*.gen.go`, `.tla`, `.cfg`, and `verification/tla/generated/proofs.lock.json` MUST NEVER be hand-edited. Routine verification MUST rely on LF-normalized SHA-256 fingerprint caching in `proofs.lock.json` so unchanged verified models skip TLC in 0s (never pass `--force` by default), paired with mutation/negative-control formal tests (`//go:build formal`) enforced by `tools/formallock`.

### IV. Runtime Enforcement, Researcher Typed-Tool Gates & Read-Only Semantic QC

Epistemic integrity, phase separation, and artifact safety MUST be enforced deterministically by trusted runtime mechanisms rather than prompt instructions:

- **Logical Closed-Book Enforcement & Host-Trusted Tools**: Open-world source acquisition MUST remain restricted to `Collection` sessions; `Closed Research`, `Collection QC`, and `Final QC` MUST have acquisition tools omitted and forbidden built-ins blocked via `PreToolUseCheck` (while honoring the configured `sandbox.network` attribute). All `r42_*` protocol tools, `r42_starlark`, and `go_tool` handlers MUST execute in-memory on the trusted `r42 nib-executor` host side (`InvokeHostTool`), with credentials resolved via `SecretRef` and 8 KiB sliding-window log redaction.
- **Mechanical Checks in Researcher Typed Tools**: All code-decidable checks—JSON schemas, required fields, enums, ID uniqueness, citation/quote existence, artifact paths, phase-transition gates, and Unicode-whitespace-normalized quote matching—MUST execute synchronously inside researcher-facing typed tools and return all detected issues in one batch for immediate repair.
- **Strictly Read-Only Semantic QC + `revise_triage`**: `Final QC` MUST remain strictly read-only (zero candidate artifact mutation tools; read-only projection tools with shell disabled). Issues MUST use structured `QCLedger` severities (`blocker` requiring concrete semantic/evidence trigger vs non-blocking `nit` / `suggestion`). Optional zero-container single-shot `qc { revise_triage {} }` filters pedantic blockers to `nit` (turning all-downgraded `revise -> pass` immediately; routing remaining genuine `blocker`s back to `Closed Research` to repair via `r42_patch_markdown` / typed tools; failing open to `keep_blocker` on timeout/HTTP error while honoring parent `ctx.Err()`).

### V. Pure Client-Server Dual-Mode `nib` Substrate & Zero-Credential Compute Plane

`r42` v2.0.0 separates research domain planning/control from distributed compute execution via `github.com/lonegunmanb/sofa/nib/...`:

- **Offline Plan, Client-Server Apply**: `r42 plan` compiles HCL modules locally via `golden` into a self-contained immutable `.r42plan` archive. `r42 apply` operates strictly as a client submitting `.r42plan` to `r42 server` and streaming SSE/WS events to TUI / `--ui=jsonl`.
- **Single-Node & Shared-Cluster Parity**: `r42 server --dev` (single-node embedded `DaprActorHost` co-hosting `r42` Actors, `nib` Actors, built-in Worker, and mounted `nib/webui`) and distributed cluster mode (`--nib-endpoint` targeting a shared multi-tenant `nib` pool with `OwnerRef.Namespace = "r42"`) MUST traverse the exact same `nib/client`, `nib.executor.v1` (`r42 nib-executor`), and `nib.harness.v2` (`TurnGate` + `ContextGovernor`) plugin protocols.
- **Zero-Credential Workers & Phase-Handoff Failover**: Compute workers MUST NOT hold global S3/DB/control-plane credentials; all phase-handoff checkpoints (`Collection` batch checkpoint, `Collection QC`, `Research`, `Final QC`), upstream `research.*.path` workspace archives, and `r42.s3_folder.v1` uploads MUST flow through task-scoped `PresignedHTTPBlobStore` capabilities with end-to-end SHA-256 verification.

### VI. Pure Domain Core, Single Deliverable Binary & Fast Quality Gates

Codebase portability, clean packaging, and fast deterministic verification MUST be preserved as first-class constraints:

- **Pure Domain Kernel**: Actor domain packages (`internal/actor/**/domain`) and workflow state machines MUST remain pure deterministic Go functions free of `time.Now()`, randomness, filesystem/network I/O, and mutable package globals, enforced statically via `tools/hookspurity`.
- **Strict `nib` Boundary, Zero-CGo & Single Binary Packaging**: Production and test builds MUST remain pure Go (`CGO_ENABLED=0`). `r42` MUST NEVER import `sofa/{internal,cmd,tools,pkg}` (only `github.com/lonegunmanb/sofa/nib/...`). `cmd/` MUST contain ONLY `cmd/r42` (exposing `r42 nib-executor` as a hidden subcommand for `nib` worker clusters); all internal developer/verification tools MUST live under `tools/`.
- **Zero Custom Frontend Maintenance in v2.0.0**: `r42` v2.0.0 registers its 4-phase `ExecutorSchema` and `RunRef` hybrid topology with `nib` and directly mounts/reuses `nib/webui` rather than maintaining a separate `web/` frontend.
- **Fast Gatekeeper (`<= 60s` warm incremental budget)**: Every slice MUST pass `go run ./scripts/check-go-quality.go` (`--full` before slice closure / PR), combining LF-normalized `gofmt`, incremental reverse-dep `go vet` + `golangci-lint`, `go test` with `15s` `slowtest` budget, bidirectional `deadcode` allowlist checks, `formallock`, `hookspurity`, and on-demand cached TLC proofs.

## Technical Stack & Architectural Boundaries

- **Language & DSL**: Go 1.27+ (`module github.com/lonegunmanb/r42`, `CGO_ENABLED=0`), `hashicorp/hcl/v2`, and `github.com/lonegunmanb/golden`.
- **Distributed Framework (`Dapr` + `nib`)**: `github.com/dapr/go-sdk` + `github.com/lonegunmanb/sofa/nib/...`:
  - **Dapr Actors & Reminders (`scheduler` + `daprd`)**: `ConfigActor("global")`, `OperatorActor("global")`, `RunActor("<run_id>")`, `EventJournalActor("global")` (co-hosted with embedded `nib` `TaskActor`/`ProcessRegistryActor`/`DependencyGateActor` under one `actorStateStore: "true"` in `--dev` mode).
  - **Dapr State Store**: `state.sqlite` (`cleanupInterval=0s`) locally; `state.postgresql` v2 in cluster mode.
  - **Dapr Pub/Sub + Durable Outbox**: `pubsub.in-memory` locally; `pubsub.redis` in cluster mode.
  - **Dapr Service Invocation & Secret Store**: Authenticated internal RPCs + encrypted secret storage (`ConfigActor` fails closed in cluster mode; falls back to server process `os.Getenv` in `--dev` when unset).
- **Control-Plane & Ecosystem Surfaces**: REST + SSE/WebSocket API (`0600 server.token` local auto-auth) -> `cmd/r42` CLI (`server`, `apply`, `runs`, `secret`, `workers`, `events watch`, `nib-executor`, `mcp stdio`) -> MCP Server (`/mcp` + SEP-3415 `events/list|poll|stream` + Standard Webhooks for `nerv`/`Cortex`) -> mounted `nib/webui`. `erya` integration remains decoupled via standard `mcp_server` / typed tools.

## Development Workflow & Quality Gates

1. **Pre-Specify Investigation & Right-Sizing**: Verify upstream `golden`, `dapr`, and `nib` contracts and measure existing `r42` package LOC first; split any slice exceeding `SWU <= 12` and pass independent adversarial design review before entering `/speckit-specify`.
2. **Specify (`/speckit-specify` & `/speckit-clarify`)**: Author user/operator stories, state/epistemic invariants, counterexamples (`CE-##`), and measurable acceptance criteria in `specs/<###-feature>/spec.md`.
3. **Plan (`/speckit-plan`)**: Resolve technical unknowns in `research.md`, author formal Actor specs (`contracts/actors/*_spec.go`) and API schemas first, and pass the **Constitution Check** gate in `plan.md`.
4. **Tasks (`/speckit-tasks` & `/speckit-analyze`)**: Generate dependency-ordered surgical tasks in `tasks.md` with mandatory Red test tasks preceding implementation tasks.
5. **Implement & Verify (`/speckit-implement`)**:
   - Execute strict Red-Green-Refactor TDD.
   - Pass `go run ./scripts/check-go-quality.go --full` and CI workflow coverage self-check (`AGENTS.md` §1.4).
   - Complete independent read-only `code-reviewer` sub-agent review (`AGENTS.md` §2) and verify absence of repository-root `break` pause signals (`AGENTS.md` §6) before advancing.

## Governance

This Constitution supersedes ad-hoc shortcuts and generic template defaults across `r42`. Every specification, plan, task list, and independent review MUST verify compliance with Core Principles I–VI; any temporary architectural exception MUST be justified in the feature `plan.md` `Complexity Tracking` table with a concrete removal milestone and approved by the human maintainer.

Amendments to this Constitution require explicit user approval, a Sync Impact Report during review, synchronized updates to `AGENTS.md` when agent workflow rules change, and semantic versioning (`MAJOR` for backward-incompatible principle removals or redefinitions, `MINOR` for new principles or materially expanded constraints, `PATCH` for wording clarifications).

**Version**: 1.0.0 | **Ratified**: 2027-01-01 | **Last Amended**: 2027-01-01
