---
name: "golang-gopls"
description: "Semantic Go code intelligence via `gopls` CLI for r42 — go-to-definition, find references, implementation/call hierarchy, workspace symbol search, diagnostics, safe rename, imports/formatting, and code actions. Use when navigating Go code, checking blast radius before edits, running type-checked diagnostics, or performing mechanical refactors without MCP."
compatibility: "Requires go and gopls (v0.20+) on PATH."
metadata:
  source: "Adapted from sofa/erya golang-gopls for r42 (CLI-only, no MCP)"
---

# Go Semantic Code Intelligence (`gopls` CLI for `r42`)

**Persona:** Reach for semantic code intelligence instead of text grep whenever a question is about the resolved Go build — `grep`/`rg` finds text; `gopls` finds types, call graphs, interface implementations, and shadowing.

In `r42`, `gopls` is invoked directly via the **`gopls` CLI** (no MCP server required). For multi-step structural refactors (v2.0.0 `nib` / Dapr Actor migration, cycle-breaking, bulk rewrites), pair this skill with `golang-refactoring`.

> **Daemon mode (avoid cold starts):** Prefer `gopls -remote=auto -remote.listen.timeout=15m <subcommand> ...` so a warm background `gopls` daemon stays resident in memory (~0.2s per call instead of 5–15s cold starts on every invocation). When overriding `GOOS` or `GOFLAGS` (e.g. `-tags=formal` or `-tags=integration`), omit `-remote` so the default daemon view is not polluted.

## Core CLI Workflows

### Read Workflow (Understand Before Editing)

1. **Workspace & symbol lookup** — locate a symbol across the repo without guessing file paths:
   ```sh
   gopls workspace_symbol -matcher fuzzy 'ResearchPlan'
   ```
2. **File outline** — inspect a file's top-level declarations:
   ```sh
   gopls symbols internal/workflow/state.go
   ```
3. **Jump to definition / implementations / call graph**:
   ```sh
   gopls definition internal/workflow/state.go:42:6
   gopls implementation internal/workflow/state.go:42:6
   gopls call_hierarchy internal/workflow/state.go:42:6
   ```
   > **Note:** `call_hierarchy` only shows **static** calls (calls through function values or interface methods are invisible). Corroborate with `gopls references` when dynamic dispatch matters.

### Edit Workflow (Verify Until Clean)

1. **Blast-radius check** before modifying any definition:
   ```sh
   gopls references -d internal/workflow/state.go:42:6
   ```
2. **Make edits** — prefer `gopls rename -w` or `gopls codeaction -exec -w` for mechanical transforms; preview with `-d` (diff) or `-l` (file list) first when unsure.
3. **Organize imports & format**:
   ```sh
   gopls imports -w path/to/file.go
   gopls format -w path/to/file.go
   ```
4. **Diagnostics on changed files**:
   ```sh
   gopls check -severity=warning path/to/file.go
   ```
5. **Run `r42` verification gates** after edits:
   ```sh
   go test ./<changed-package-path> -count=1
   go run ./scripts/check-go-quality.go
   ```

## `r42`-Specific Gotchas

- **OS & build-tag scoping:** `gopls references` and `gopls check` only see the build configuration of the queried file. `r42` uses `_windows.go` / `_unix.go` files and `//go:build formal`, `integration`, `with_tla` tags. Temporarily set `GOOS` or `GOFLAGS` when checking cross-platform or build-tagged impact:

  **PowerShell:**
  ```powershell
  $env:GOOS = "linux"; gopls references internal/tool/exec.go:25:6; Remove-Item Env:GOOS
  $env:GOFLAGS = "-tags=formal"; gopls check contracts/actors/run_spec_test.go; Remove-Item Env:GOFLAGS
  ```
- **Generated files (`DO NOT EDIT`):** `*.pb.go` and `internal/actor/gen/**/*_actor.gen.go` receive no `gopls` code actions. Edit the source `.proto` or `contracts/actors/*_spec.go` and regenerate instead of patching generated files.
- **HCL / JSON / YAML tags & `text/template`:** `gopls rename` only verifies Go compilation — it cannot see `hcl:"..."`, `json:"..."`, `yaml:"..."` struct tags, `text/template` fields, or reflection. Always `rg` for the old name after renaming tagged or template-referenced fields.

## Quick Command Reference

| Goal | Command |
| --- | --- |
| Fuzzy-find symbol | `gopls workspace_symbol -matcher fuzzy '<query>'` |
| File symbol outline | `gopls symbols <file>` |
| Go to definition | `gopls definition <file:line:col>` |
| Find all references | `gopls references [-d] <file:line:col>` |
| Interface implementations | `gopls implementation <file:line:col>` |
| Static callers / callees | `gopls call_hierarchy <file:line:col>` |
| Function signature | `gopls signature <file:line:col>` |
| Compiler + analyzer diagnostics | `gopls check [-severity=error\|warning] <file...>` |
| Safe rename (preview / write) | `gopls rename [-d\|-w] <file:line:col> <NewName>` |
| Organize imports | `gopls imports -w <file...>` |
| Canonical format | `gopls format -w <file...>` |
| List / run code actions | `gopls codeaction [-kind=<kind>] [-exec -d\|-w] <file:line:col>` |

## Detailed References

- **[references/cli.md](references/cli.md)** — Position syntax, global flags, shared write flags, navigation/transformation/codeaction/codelens commands, and full `CodeAction` kind reference.
- **[references/features.md](references/features.md)** — Semantics and edge cases of `gopls` navigation, diagnostics, and refactoring transforms.
