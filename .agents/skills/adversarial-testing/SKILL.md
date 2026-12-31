---
name: "adversarial-testing"
description: "Mechanical adversarial testing discipline for r42: mode-safe TDD (test-author vs implementation), real entry/serialization seams, and a 5-probe bug-escape matrix targeting sibling-method interference, key/quota collisions, weak oracles, fault-rollback pollution, and in-memory seam bypasses."
---

# Adversarial Testing Discipline (`r42`)

Tests written to confirm your own mental model typically verify the happy path while leaving real failure seams wide open. Before completing your task, switch hats and **mechanically falsify** the change across real boundaries.

Pair this skill with `r42-testing-and-gatekeeper` for `r42`'s concrete `testify`, `paralleltest`, `goleak`, and `scripts/check-go-quality.go` conventions.

## 1. Execution Mode Contract (Test-Author vs. Implementation)

Identify your role in the workflow first and follow its exact gate:

- **Test-Author Mode (pre-implementation / `*_tests` worker)**:
  - Strictly respect allowed `writable_paths`. Do not write tests requiring hooks in read-only modules unless those hooks already exist.
  - **Compilation & Unimplemented Symbols**: Drive new behavior through **existing public entrypoints** (CLI args, command dispatchers, HCL/DSL parsers, message envelopes, public interfaces) whenever feasible. Reference brand-new symbols only if stubs already exist or your writable scope explicitly permits adding minimal signature stubs.
  - **No Line-1 Skip**: Execute full fixture setup and the real production trigger FIRST. For bug fixes, assert that the **current broken behavior reproduces** first (for greenfield features, assert valid fixture setup and baseline pre-state instead), then place a single greppable skip marker (`t.Skip("PENDING_IMPL: <expected post-fix invariant>")`) **immediately before** assertions requiring unimplemented code.
- **Implementation / Standalone Mode (`*_impl` or single-pass worker)**:
  - **Zero Ghost Skips**: Eliminate every `PENDING_IMPL` skip in touched modules (`go run ./scripts/check-go-quality.go -enforce-pending-impl` must pass with zero matches) and turn pre-authored assertions green without weakening them.
  - When fixing bugs or working single-pass: write the failing test reproducing the **exact real failure shape** FIRST, confirm it fails, then implement the minimal fix.

## 2. The 5 Mechanical Adversarial Probes

Consolidate adversarial scenarios into a dedicated `Test<Feature>_Adversarial` suite/matrix (plus race/concurrency checks where applicable). At the top of that test function, write a 5-line comment mapping **Probe 1–5** to either the specific subtest covering it or `N/A (<concrete structural reason, e.g., pure stateless string normalizer>)`.

1. **Sibling Entrypoints & Background Loops (`New State × Existing Operations`)**
   - Locate the state owner (Actor, workflow coordinator, snapshot registry, or state machine) and enumerate **all existing public operations, lifecycle teardown hooks (`Close`/`Stop`/`Cancel`), and background loops/timers**.
   - While the owner is in the **new or modified state** (e.g., `checkpoint_pending`, `PAUSING`, `WAITING_DEPS`), interleave and concurrently invoke existing sibling read/write operations and teardown hooks (with `-race` enabled) to catch state clobbering, stale projections, data races, and false completion signals.

2. **Shared Container, Key-Space & Quota Collision**
   - Whenever distinct concepts share a map, table, cache, registry, or namespace: inject **identical raw IDs/names across distinct entity kinds, dynamic `for_each` member keys, namespaces, or `(Generation, Attempt)` epochs** and assert zero overwrite or cross-scope leakage.
   - **Full-Quota Preemption**: Fill user/tool payload capacity to its exact hard limit (e.g., `collection_batch_size` 10/10 registrations, tool-call quota limit, ring-buffer cap), then trigger control/protocol actions (checkpoint, pause, cancel, finalize) to verify control paths are never starved by user data limits.

3. **Independent Oracles & Lifecycle Survival (No Self-Blinding)**
   - **Do not trust self-reported telemetry** (e.g., `result.RoundsUsed` or in-memory flags cleared within the same step). Wrap underlying storage, `BlobStore`, or `Session` sinks with an independent spy/counter to verify actual read/write/RPC counts and resource bounds.
   - Verify state invariants survive **persistence reload / Actor deactivation (`MemStateManager.SimulateDeactivate`) / checkpoint restore AND a subsequent sibling mutation** — not merely an immediate in-memory getter.
   - **Killability Check**: Temporarily remove the production guard mentally (or locally); if the test would still pass, the assertion is self-blinding and must be rewritten.

4. **Fault-Rollback Purity, In-Flight Cancellation & Context Switch**
   - **Failed-Write / Failed-Load Purity**: Inject persistence/Blob/Reminder write failures; assert in-memory state or projections **do not expose uncommitted mutations** (e.g., failed `RegisterReminder` or `SaveAtomic` must roll back cleanly).
   - **In-Flight & Idempotent Replay**: Cancel or advance `Epoch`/`Generation` while an async task or tool call is in-flight (late completions must be fenced off). Replay duplicate events/commands and Unicode-whitespace variants without double-transitioning or false conflicts.
   - **Principal / Tenant Isolation**: Verify cross-namespace (`OwnerRef.Namespace`) or cross-block artifact/snapshot requests fail closed without existence side-channels.

5. **Zero-Bypass External Seam & Production Assembly**
   - Instantiate components through the **real production constructor/wiring path** with realistic defaults (including `nil`/unset optional blocks and default flags) rather than hand-crafted struct literals that bypass validation.
   - Cross at least one **real external serialization or I/O boundary** matching the component's actual interface (HCL source text -> `.r42plan` archive bytes, HTTP `httptest.ResponseRecorder` JSON/SSE wire bytes, gRPC/UDS loopback, or on-disk artifact files).
   - Feed boundary-hostile inputs: zero-values, omitted vs `null` vs empty collection, non-ASCII UTF-8 / CJK / irregular Unicode whitespace in evidence quotes, `../` path traversal attempts, and oversized error/tool payloads.

## 3. Determinism & Concurrency Hygiene

- **Zero Wall-Clock Oracles & Zero Brute-Force Race Loops**: Never use `time.Sleep` for synchronization and never use `time.Since` wall-clock thresholds in unit tests. Never spawn 100–1,000 brute-force goroutine iterations hoping OS scheduling stumbles onto a race: use explicit **start barriers (`close(start)`), deterministic channel/hook rendezvous points, or `testing/synctest`** with **2–4 targeted goroutines × 1–5 deterministic rounds** so the race window is hit deterministically in milliseconds.
- **Keep Unit Tests Within the `15s` Budget**: `scripts/check-go-quality.go` enforces `tools/slowtest` (`15s` per top-level `Test*`). Put multi-thousand-item throughput/scale checks in `Benchmark*`.
