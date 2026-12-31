# `gopls` Feature Semantics & Gotchas

Summary of how `gopls` resolves navigation, diagnostics, and refactoring queries under the hood.

## Navigation

- **Definition (`gopls definition`)**: Jumps to a symbol's declaration. Also resolves `go:embed` patterns to embedded files, `go:linkname` directives to linked symbols, doc-comment links, `return` to named result variables, and `goto`/`break`/`continue` to target labels/blocks.
- **References (`gopls references`)**: Lists every use of a symbol. For an interface method, includes concrete implementations; for a package declaration, includes imports and other files' package clauses; for an embedded field, reports field references.
  - **Build-tag / OS scoping**: Results reflect only the build configuration of the queried file. A query on `foo_windows.go` will not include matches in `foo_linux.go` or `//go:build formal` files unless `GOOS` or `GOFLAGS=-tags=...` is set.
  - Built-in symbols (`int`, `append`, etc.) are rejected.
- **Implementation (`gopls implementation`)**: On an interface, returns concrete implementations and sub-interfaces; on a concrete type, returns satisfied interfaces. Generic types are treated as wildcards (included if any instantiation satisfies the relation).
- **Document Symbol (`gopls symbols`)**: Outlines top-level declarations of a single file.
- **Workspace Symbol (`gopls workspace_symbol`)**: Fuzzy search across the workspace (`-matcher fastfuzzy` or `fuzzy` handles abbreviations like `MergeAct` -> `MergeActor`).
- **Call Hierarchy (`gopls call_hierarchy`)**: Shows callers and callees as a static graph.
  - **Static calls only**: Calls through function values or interface methods are invisible. Always corroborate with `gopls references` when dynamic dispatch is involved.

## Diagnostics (`gopls check`)

- Combines compiler type-checking errors with built-in `go vet`-style analyzers.
- Respects `-severity=hint|info|warning|error` (default `warning`).
- Note that `sofa` also enforces repo-specific gates (`go run ./cmd/nibboundary ./nib/...`, `go run scripts/check-go-quality.go`, and `tools/linters/hookspurity` on actor domains) that `gopls check` does not cover.

## Transformation & Code Actions

- **Rename (`gopls rename`)**: Type-checked across the workspace. Refuses rather than introducing shadowing or breaking interface satisfaction.
  - Renaming a receiver declaration (`func (s *Store) ...`) updates all methods on `*Store`; renaming a receiver use inside a method body updates only that method.
  - Renaming a `package p` clause renames the package and updates all importers.
  - **Blind spots**: Cannot see `hcl:"..."`, `json:"..."`, `yaml:"..."` struct tags, `text/template` fields, or reflection strings — always `rg` after renaming.
- **Extract (`refactor.extract.function` / `method` / `variable` / `constant` / `toNewFile`)**:
  - Uses byte-offset ranges (`file.go:#start,#end`).
  - `extract.function` / `method` can drop inline comments; always inspect `-d` diff before applying `-w`.
  - Generated files marked `DO NOT EDIT` receive no code actions.
- **Inline (`refactor.inline.call` / `variable`)**: Behavior-preserving; hoists side-effect arguments into temporaries when needed.
- **Rewrites (`refactor.rewrite.*`)**:
  - `fillStruct`: Populates missing struct-literal fields using in-scope identifiers or zero values. Searches only the current file above the cursor and requires the struct's package to already be imported (run `gopls imports -w` first).
  - `fillSwitch`: Adds missing cases for enum-like constants or type switches.
  - `removeUnusedParam`: Removes an unused parameter and updates callers.
  - `invertIf`, `splitLines`, `joinLines`, `changeQuote`: Local syntactic cleanups.
- **Add Test (`source.addTest` via `gopls codelens`)**: Generates a table-driven test skeleton in `_test.go` (using `t.Context()` on Go 1.24+ when a leading `context.Context` parameter is present).
