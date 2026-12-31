# `gopls` CLI Reference

All commands below invoke `gopls` directly from the shell (bash or PowerShell) — no MCP server or editor LSP session required.

## Table of contents

- [Position syntax](#position-syntax)
- [Global flags](#global-flags)
- [Shared write flags](#shared-write-flags)
- [Navigation commands](#navigation-commands)
- [Diagnostics](#diagnostics)
- [Transformation commands](#transformation-commands)
- [Code actions and code lenses](#code-actions-and-code-lenses)
- [Introspection](#introspection)
- [CodeAction kind reference](#codeaction-kind-reference)

## Position syntax

Two interchangeable formats locate a point in a file:

- `file.go:line:column` — both 1-indexed; columns count UTF-8 bytes, not runes or UTF-16 code units.
- `file.go:#1234` — a 0-indexed byte offset from the start of the file.

```bash
# bash / PowerShell
gopls definition internal/spec/worker.go:44:12
gopls definition internal/spec/worker.go:#1270
```

## Global flags

Flags accepted by `gopls` before the subcommand:

| Flag | Value | Purpose |
| --- | --- | --- |
| `-logfile=<path>` | file path, or `auto` | Log destination (`auto` picks a default file instead of stderr) |
| `-profile.cpu=<path>` | file path | Write a CPU profile |
| `-profile.mem=<path>` | file path | Write a memory profile |
| `-v`, `-verbose` | boolean | Verbose output |
| `-vv`, `-veryverbose` | boolean | Very verbose output |

## Shared write flags

Every command that modifies source (`format`, `imports`, `rename`, `codeaction`, `codelens`, `execute`) accepts:

| Flag | Purpose |
| --- | --- |
| `-w`, `-write` | Write the edited content back to the source file(s) |
| `-d`, `-diff` | Print a unified diff instead of writing |
| `-l`, `-list` | Print only the names of files that would be/were edited |
| `-preserve` | Combined with `-w`: keep a backup copy of each original file |

Passing none of these computes the edit without printing or writing it.

## Navigation commands

| Command | Flags | Example | Notes |
| --- | --- | --- | --- |
| `definition` | `-json`, `-markdown` | `gopls definition internal/spec/worker.go:8:6` | `-json` for structured output, `-markdown` for Markdown doc comments |
| `references` | `-d`, `-declaration` | `gopls references internal/spec/worker.go:8:6` | `-d` includes the declaration itself |
| `implementation` | none | `gopls implementation internal/spec/worker.go:8:6` | Interface <-> concrete types/methods |
| `call_hierarchy` | none | `gopls call_hierarchy internal/spec/worker.go:8:6` | Static calls only |
| `symbols` | none | `gopls symbols internal/spec/worker.go` | File-scoped outline |
| `workspace_symbol` | `-matcher=<value>` (`fuzzy`, `fastfuzzy`, `casesensitive`, `caseinsensitive`) | `gopls workspace_symbol -matcher fuzzy 'MergeActor'` | Workspace-wide symbol search |
| `signature` | none | `gopls signature internal/spec/worker.go:8:6` | Function signature at position |
| `highlight` | none | `gopls highlight internal/spec/worker.go:8:6` | Same-symbol identifier highlights |
| `prepare_rename` | none | `gopls prepare_rename internal/spec/worker.go:8:6` | Validate rename is possible before attempting |
| `links` | `-json` | `gopls links internal/spec/worker.go` | Doc/import links |
| `folding_ranges` | none | `gopls folding_ranges internal/spec/worker.go` | Collapsible regions |
| `semtok` | none | `gopls semtok internal/spec/worker.go` | Semantic token dump |

## Diagnostics

| Command | Flags | Example |
| --- | --- | --- |
| `check` | `-severity=<value>` (`hint`, `info`, `warning`, `error`; default `warning`) | `gopls check -severity=error internal/spec/worker.go` |

## Transformation commands

All accept the [shared write flags](#shared-write-flags).

| Command | Positional args | Example | Notes |
| --- | --- | --- | --- |
| `format` | `<filerange...>` | `gopls format -w internal/spec/worker.go` | Canonical `gofmt`-equivalent |
| `imports` | `<filename...>` | `gopls imports -w internal/spec/worker.go` | Adds/removes/sorts imports |
| `rename` | `<position> <new-name>` | `gopls rename -w internal/spec/worker.go:8:6 NewName` | Refuses shadowing or interface breakage |

## Code actions and code lenses

`codeaction`, `codelens`, and `execute` accept the [shared write flags](#shared-write-flags).

| Command | Extra flags | Notes |
| --- | --- | --- |
| `codeaction` | `-kind=<value>` (comma-separated, hierarchical), `-title=<regex>`, `-exec` | Without `-exec`, lists available actions; with `-exec`, runs the first match (`source.test` excluded unless requested) |
| `codelens` | `-exec` | Takes `<file>`, `<file:line>`, or `<file> <title>` |
| `execute` | none beyond write flags | Sends a raw LSP `ExecuteCommand` (`<command> <json-arg>`) |

```bash
# List available refactor actions for a position
gopls codeaction -kind=refactor internal/spec/worker.go:42:10

# Execute the first matching action and preview diff
gopls codeaction -kind=quickfix -exec -d internal/spec/worker.go

# Filter by title regex and write
gopls codeaction -kind=refactor.rewrite -title 'Fill struct' -exec -w internal/spec/worker.go:12:3
```

## Introspection

| Command | Flags | Notes |
| --- | --- | --- |
| `stats` | `-anon` | JSON summary of workspace info; populates file cache |
| `version` | none | Print `gopls` version info |
| `api-json` | none | Print full `gopls` API/settings surface as JSON |

## CodeAction kind reference

Passed to `-kind` on `codeaction` (hierarchical — `refactor` matches all `refactor.*`):

```
quickfix
refactor
refactor.extract
refactor.extract.constant
refactor.extract.function
refactor.extract.method
refactor.extract.toNewFile
refactor.extract.variable
refactor.inline
refactor.inline.call
refactor.rewrite
refactor.rewrite.changeQuote
refactor.rewrite.fillStruct
refactor.rewrite.fillSwitch
refactor.rewrite.invertIf
refactor.rewrite.joinLines
refactor.rewrite.removeUnusedParam
refactor.rewrite.splitLines
source
source.assembly
source.doc
source.fixAll
source.freesymbols
source.organizeImports
source.test
```
