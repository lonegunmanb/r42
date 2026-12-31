---
name: "golang-refactoring"
description: "Safe, tool-driven Go refactoring for r42: structural-before-behavioral discipline, blast-radius safety net, gopls CLI transforms, gradual package moves via type aliases (type X = newpkg.X), and cycle-breaking via consumer-side interfaces."
compatibility: "Requires go and gopls on PATH."
metadata:
  source: "Adapted from sofa/erya golang-refactoring for r42"
---

# Go Refactoring — Safe Structural Change for `r42`

Refactoring changes internal structure without changing observable behavior. Go's toolchain (`gopls` CLI, `gofmt -r`, `go fix`, `go vet`) proves key transforms safe by construction; for everything reflection or tags can reach (`json`, `hcl`, `cty`, `text/template`), tests remain the safety net.

## The Core Loop

**Understand → Safety net → Small tool-driven step → Verify → Atomic single-category commit.**

1. **Understand** — Map blast radius before editing using `gopls references` and `go list -f '{{.Imports}}'`.
2. **Safety net** — Gate caution on the *blast radius's* coverage, not repo-wide coverage:
   - **High (≥80% touched-function coverage):** Refactor with tools; verify with `go run ./scripts/check-go-quality.go` after each step.
   - **Medium (~40–80%):** Add targeted table-driven tests covering the touched paths and confirm they pass *before* refactoring.
   - **Low/Zero (<40% or uncovered touched lines):** Write characterization (pinning) tests first, introduce a minimal consumer-side interface seam if needed, and restrict transforms to `gopls rename` / `gopls codeaction -kind=refactor.inline.call` until a net exists.
3. **Small tool-driven step** — Prefer `gopls` CLI or `gofmt -r` over hand-edits (see [references/go-tooling.md](references/go-tooling.md)).
4. **Verify** — Run the repo gatekeeper after every step:
   ```powershell
   go run ./scripts/check-go-quality.go
   ```
   Use `go run ./scripts/check-go-quality.go --full` before final slice closure or PR submission.
5. **Atomic single-category commit** — Purely structural or purely behavioral, never both. Start each step from a clean baseline; if a mechanical step goes red, revert and re-attempt instead of patching forward.

## Hard Rules

- **Structural before behavioral — never mix them.** Complete and verify structural moves (package extractions, renames, interface seams) before introducing behavioral changes or distributed protocol wiring.
- **Prefer `gopls` CLI over hand-edits.** `gopls rename -w` and `gopls codeaction -exec -w -kind=refactor.inline.call` are behavior-preserving by construction. Treat a `gopls` refusal as a real semantic hazard, never a tool bug to bypass by hand.
- **Move types across packages via real type aliases (`type X = newpkg.X`).** Never `type X newpkg.X` (which creates a distinct, incompatible type). When migrating v1 packages toward `nib` SPIs or generated Actor DTOs, move the definition first, leave a `type Old = newpkg.New` alias in the legacy package, migrate callers incrementally, then delete the alias once `gopls references` returns zero call sites. See [references/structural.md](references/structural.md).
- **Break import cycles with a consumer-side interface first.** Define a narrow interface in the consuming package naming only the methods it calls; Go's implicit interface satisfaction decouples the producer with zero call-site changes.
- **Grep for tags and reflection after any rename.** `gopls rename` cannot see `json`/`hcl`/`yaml` struct tags or `cty` field names.

## Common Transforms Quick Reference

| Smell / Goal | Mechanical Tool / Technique | Risk |
| --- | --- | --- |
| Misleading symbol or package name | `gopls rename -w file.go:line:col NewName` | Low |
| Trivial wrapper / forwarding call | `gopls codeaction -exec -w -kind=refactor.inline.call file.go:line:col` | Low |
| Long function / mixed abstraction | `gopls codeaction -exec -w -kind=refactor.extract.function file.go:#start,#end` (check comments!) | Medium |
| Bloated file in same package | `gopls codeaction -exec -w -kind=refactor.extract.toNewFile file.go:#start,#end` | Low |
| Move type across packages | Real alias `type Old = newpkg.New` + incremental caller migration | High |
| Import cycle | Consumer-side interface → leaf package → `internal/` → mediator | High |
| Repeated expression rewrite | `gofmt -r 'pattern -> replacement' -w .` + `gopls imports -w` | Low |

## Detailed References

- **[references/structural.md](references/structural.md)** — The 4 cycle-breaking strategies, package boundary design, type-alias gradual code repair, `init()`/global state decoupling, and common mistakes.
- **[references/go-tooling.md](references/go-tooling.md)** — `gopls` CLI command reference, `gofmt -r`, `//go:fix inline`, bulk rewrite escalation, and `deadcode`.
