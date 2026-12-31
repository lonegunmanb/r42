---
name: "r42-testing-and-gatekeeper"
description: "How to write idiomatic, linter-clean Go tests in r42 (Red-Green-Refactor TDD, stretchr/testify + testifylint, paralleltest, goleak, Tier-1 MemHarness/ResponseRecorder vs Tier-2 integration vs formal TLA+ proofs.lock.json, Researcher typed-tool vs QC testing) and how to invoke r42's cross-platform quality gatekeeper (`go run ./scripts/check-go-quality.go`). Use whenever writing, debugging, or running tests and pre-commit quality gates in r42."
---

# `r42` Testing & Gatekeeper Guide

Every Go code change in `r42` MUST follow strict **Red → Green → Refactor** TDD (`AGENTS.md` §1) and pass the cross-platform Go quality gatekeeper (`go run ./scripts/check-go-quality.go`) before commit or independent review.

For mechanical edge-case falsification (`Test<Feature>_Adversarial` 5-probe matrix), pair this skill with `adversarial-testing`.

---

## 1. How to Invoke the Gatekeeper (`scripts/check-go-quality.go`)

`scripts/check-go-quality.go` is `r42`'s single cross-platform verification entrypoint across Windows (PowerShell), macOS, and Linux (no bash/POSIX shell required).

### Common Commands

```powershell
# 1. Default fast incremental gate (<= 60s target; use after every TDD step!)
#    Runs LF-normalized gofmt, go vet & golangci-lint on git-changed packages +
#    transitive reverse dependencies, and overlaps go test (with slowtest 15s
#    budget) + deadcode + formallock + hookspurity (when present) + on-demand TLA+.
go run ./scripts/check-go-quality.go

# 2. Inner-loop targeted Red/Green TDD while iterating on a single test
go test ./internal/workflow -run TestStateMachine_CheckpointBoundary -count=1 -v

# 3. Full-repository gate (mandatory before opening a PR / closing a slice)
#    Runs lint + vet + tests across ./..., auto-enabling -race when a C compiler
#    (gcc/clang) and CGO target support are available.
go run ./scripts/check-go-quality.go --full

# 4. Enforce zero leftover PENDING_IMPL / t.Skip markers on implementation PRs
go run ./scripts/check-go-quality.go --full -enforce-pending-impl

# 5. Include Tier-2 real-dependency integration tests (//go:build integration)
go run ./scripts/check-go-quality.go --with-integration

# 6. Trigger TLA+ drift & incremental TLC verification (uses proofs.lock.json cache!)
go run ./scripts/check-go-quality.go --all-tla
```

> **CRITICAL TLA+ Cache Rule:** **NEVER pass `--force-tla` or set `R42_FORCE_TLA=1` by default.** Always rely on `verification/tla/generated/proofs.lock.json` LF-normalized SHA-256 fingerprint caching so unchanged verified models skip TLC in `0s`. Only use `--force-tla` when explicitly asked by the human maintainer or after a TLC toolchain upgrade.

### Gatekeeper Stages & Allowlists

`go run ./scripts/check-go-quality.go` executes 5 deterministic stages:

1. **`[1/5] gofmt`**: LF-normalized `go/format` check across all `.go` files (tolerates Windows `CRLF` working trees without false positives; skips `.git`, `.r42*`, `testdata`, `vendor`, `.cache`).
2. **`[2/5] scope`**: Computes git-changed files (`git status --porcelain -z` + `git diff --name-only -z HEAD`) and expands their transitive reverse-dependency closure via `go list -json ./...`. Pure doc/spec changes (`*.md`, `docs/`, `specs/`, `.specify/`, `.agents/`) short-circuit after `gofmt` + `formallock`.
3. **`[3/5] static`**: Runs `go vet` (including `./scripts/check-go-quality.go`) and `golangci-lint run --allow-parallel-runners` under `CGO_ENABLED=0`.
4. **`[4/5] overlap`** (runs concurrently):
   - **`go test -json -count=1`** streamed through `tools/slowtest`: prints the Top-5 slowest tests and fails closed if any non-allowlisted top-level `Test*` exceeds **`15s`** (`R42_SLOW_TEST_BUDGET`, listed in `scripts/slow-test-allowlist.txt` as `<pkg> <TestName> # <mandatory reason>`).
   - **`deadcode -test -json ./...`** diffed bidirectionally via `tools/deadcodecheck` against `scripts/deadcode-allowlist.txt` (`<file> <FuncOrMethod> # <mandatory reason>`): fails both on **new unreachable functions** and on **stale allowlist entries** whose symbol was wired up or removed.
   - **`formallock`**: statically checks `//go:build formal` tests via `go/ast` to ensure positive TLC tests consult `proofs.lock.json` before invoking `tlcrunner`.
   - **`hookspurity`**: automatically runs `go run ./tools/hookspurity/cmd/hookspurity ./...` once `tools/hookspurity` is present, enforcing pure deterministic domain packages.
5. **`[5/5] tla`**: Runs `go run ./scripts/verify-tla.go` on demand whenever `contracts/actors/`, `tools/specgen/`, `verification/tla/`, or `scripts/verify-tla.go` changed (or `proofs.lock.json` is absent).

### Environment Variable Overrides

| Flag | Environment Variable | Purpose |
| :--- | :--- | :--- |
| `--full` | `R42_QUALITY_FULL=1` | Force full-repo `./...` lint and test scope |
| `--no-race` | `R42_NO_RACE=1` | Disable `-race` in `--full` mode |
| `--with-integration` | `R42_WITH_INTEGRATION=1` | Also run `-tags=integration` tests |
| `--all-tla` | `R42_ALL_TLA=1` | Run `scripts/verify-tla.go` even without formal file diffs |
| `--force-tla` | `R42_FORCE_TLA=1` | Bypass `proofs.lock.json` cache (human-requested only!) |
| `-enforce-pending-impl` | `R42_ENFORCE_PENDING_IMPL=1` | Fail on `PENDING_IMPL` markers in `*_test.go` or `go test` skips |
| — | `R42_SLOW_TEST_BUDGET=15s` | Override single-test duration budget (`0` disables) |
| — | `R42_GOLANGCI_LINT=<path>` | Override `golangci-lint` binary path |

---

## 2. How to Write Tests in `r42`

### 2.1 `.golangci.yml` Test Linters You MUST Satisfy on First Write

`r42`'s `.golangci.yml` enables strict test linters (`tests: true`) plus **`gofumpt` (`extra-rules: true`)** and **`godot`**:

- **`paralleltest`**: Top-level `Test*` functions AND every table-driven `t.Run(tc.name, func(t *testing.T) { ... })` subtest MUST call `t.Parallel()` unless they mutate process-wide state (such as `t.Setenv` or `os.Chdir`, which Go forbids combining with `t.Parallel()`).
- **`testifylint`**:
  - Use `require.NoError(t, err)` / `require.Error(t, err)` / `require.ErrorIs(t, err, target)` for preconditions where continuing would panic or produce noise; use `assert.*` for independent multi-field assertions.
  - Put **expected** before **actual**: `assert.Equal(t, want, got)` (never `assert.Equal(t, got, want)`).
  - Use `assert.Empty(t, x)` / `assert.Len(t, x, n)` instead of `assert.Equal(t, 0, len(x))`; use `assert.True(t, ok)` instead of `assert.Equal(t, true, ok)`; use `require.JSONEq` for JSON payloads.
- **`thelper`**: Every test helper function accepting `*testing.T` or `testing.TB` MUST call `t.Helper()` as its first statement.
- **`usetesting`**: Always use `t.TempDir()`, `t.Setenv()`, and `t.Context()` instead of `os.MkdirTemp`, `os.Setenv`, or manual `context.WithCancel(context.Background())` boilerplate.
- **`godot` & `gofumpt`**: Top-level exported/package doc comments must end with a period `.`, and files must be formatted with `gofumpt` / `gofmt`.

### 2.2 Canonical Table-Driven + `goleak` Template

```go
package workflow_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func TestPhaseTransition(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		initial string
		action  string
		want    string
		wantErr error
	}{
		{
			name:    "checkpoint locks collection turn until collection qc",
			initial: "collection",
			action:  "accept_checkpoint",
			want:    "collection_qc",
		},
		{
			name:    "reopen fails when collection round budget exhausted",
			initial: "collection_qc",
			action:  "needs_more_at_limit",
			wantErr: ErrCollectionBudgetExhausted,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := ApplyTransition(tc.initial, tc.action)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
```

### 2.3 Three-Tier Test Pyramid & Infrastructure Budget

Keep unit tests fast (`< 15s` per `Test*`, zero external daemons for `go test ./...`):

1. **Tier 1 — Fast In-Process Unit & Contract Tests (Default, no build tag)**:
   - **HTTP / REST / SSE Handlers**: Use `httptest.ResponseRecorder` (`handler.ServeHTTP(rec, req)`) by default rather than spinning up real TCP `httptest.NewServer` listeners for routing, status-code, auth/namespace masking, and JSON envelope tests.
   - **Dapr Actors & Pure Domains**: Exercise pure domain reducers directly and generated Actors via in-memory `actorrt.MemHarness` + `InMemoryBus` (`MemStateManager.SimulateDeactivate()` to verify state survives persistence reload) with zero `daprd` subprocesses.
   - **Researcher Typed Tools vs. QC**:
     - Test all mechanical checks (schema, required fields, enums, ID uniqueness, citation existence, and **Unicode-whitespace-normalized quote matching** that folds leading/trailing/repeated spaces, `\n`, and `\t` while rejecting lexical/punctuation/ID/URL mismatches) directly against the **researcher typed-tool handlers**, asserting that all mechanical issues are returned in a single batch response.
     - Test QC sessions strictly for **semantic verdict routing** and read-only projection tool scoping—never write tests expecting QC to run shell commands or duplicate mechanical schema validators (`AGENTS.md` §4).
2. **Tier 2 — Real-Dependency Integration Tests (`//go:build integration`)**:
   - Place real `daprhost` (`scheduler + daprd`), container sandbox (`Podman`/`Docker`), `versitygw` S3, or multi-process `nib worker` <-> `r42-executor` tests behind `//go:build integration`, executed via `go run ./scripts/check-go-quality.go --with-integration`. Keep 3–5 high-signal seam tests per boundary rather than duplicating combinatorial matrices over heavy infra.
3. **Tier 3 — Formal TLA+ Model-Checking Tests (`//go:build formal`)**:
   - Every positive formal test MUST check `proofs.lock.json` (`VerifyCached` / `ShouldSkipTLC`) before calling `tlcrunner` (enforced statically by `tools/formallock`).
   - Pair every Actor/state-machine spec with mutation negative-control tests (`TestFormal_*_NegativeControl` / `*Mutation*`) proving TLC catches injected invariant violations, keeping `SOFA_TLC_MAX_HEAP=1536m SOFA_TLC_WORKERS=2 GOMEMLIMIT=3GiB`.
