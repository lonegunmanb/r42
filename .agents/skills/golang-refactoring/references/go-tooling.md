# Go Refactoring Tooling (`gopls` CLI & `sofa` Quality Gates)

Pick the least-powerful mechanical tool that safely solves the transform. All commands below run directly from the shell — **no MCP server required**.

## 1. `gopls` CLI — Primary Refactoring Actuator

`gopls` is type-checked and workspace-aware. Preview any edit first with `-d` (diff) or `-l` (file list), then apply with `-w` (write).

### Blast-Radius Discovery (`references`, `check`)

```powershell
# Find every reference to a symbol by package + name
gopls references -pkg github.com/lonegunmanb/sofa/internal/spec Worker

# Or by file position (1-based line:col or byte #offset)
gopls references -pos internal/spec/worker.go:42:6

# Include declaration and 1 line of context
gopls references -d -context=1 -pkg github.com/lonegunmanb/sofa/internal/spec Worker

# Run gopls diagnostics on specific files
gopls check internal/spec/worker.go
```

### Safe Workspace Rename (`rename`)

Refuses rather than silently introducing shadowing or breaking interface satisfaction.

```powershell
# Preview unified diff (default)
gopls rename -d -pkg github.com/lonegunmanb/sofa/internal/spec OldName NewName

# Apply across workspace
gopls rename -w -pkg github.com/lonegunmanb/sofa/internal/spec OldName NewName

# Or by file:line:col / file:#offset
gopls rename -w internal/spec/worker.go:42:6 NewName
```

Special cases:
- Renaming the package name in `package p` renames the package and updates all importers.
- Renaming a receiver *declaration* (`func (s *Store) ...`) updates all methods on that type; renaming a receiver *use* inside a method body updates only that method.
- **After every rename**, grep for `json`/`hcl`/`yaml` struct tags, `text/template` fields, and string-based reflection references — `gopls` only checks Go compilation.

### Code Actions: Inline, Extract & Local Rewrites (`codeaction`)

Omit `-exec` to list available actions at a position; pass `-exec -d` to preview and `-exec -w` to apply.

```powershell
# List available refactor actions at a position or range
gopls codeaction -kind=refactor file.go:42:10

# Inline a call site (provably behavior-preserving; hoists side-effect args into temps)
gopls codeaction -exec -w -kind=refactor.inline.call file.go:42:10

# Extract function or method (Medium risk — always diff & check comments survived!)
gopls codeaction -exec -w -kind=refactor.extract.function file.go:#start,#end
gopls codeaction -exec -w -kind=refactor.extract.method   file.go:#start,#end

# Extract variable / constant / inline variable
gopls codeaction -exec -w -kind=refactor.extract.variable file.go:#start,#end
gopls codeaction -exec -w -kind=refactor.extract.constant file.go:#start,#end
gopls codeaction -exec -w -kind=refactor.inline.variable  file.go:42:10

# Move top-level declaration(s) to a new file in the same package
gopls codeaction -exec -w -kind=refactor.extract.toNewFile file.go:#start,#end

# Remove an unused parameter across callers
gopls codeaction -exec -w -kind=refactor.rewrite.removeUnusedParam file.go:42:18
```

### Imports Cleanup (`imports`)

```powershell
# Organize and update imports for one or more files (equivalent to goimports)
gopls imports -w path/to/file.go
```

## 2. Bulk Mechanical Rewrite Ladder

When the same edit recurs across many call sites, escalate in order of power instead of hand-editing:

### `gofmt -r` — Syntactic, Single-Expression

Fast and built into Go, but type-unaware (single lowercase identifiers act as wildcards):

```powershell
gofmt -r 'bytes.Compare(a, b) == 0 -> bytes.Equal(a, b)' -d .   # preview
gofmt -r 'bytes.Compare(a, b) == 0 -> bytes.Equal(a, b)' -w .   # apply
gofmt -s -w .                                                   # simplify slices/literals
```

### `//go:fix inline` + `go fix` — Machine-Executable Deprecation Inlining

Add `//go:fix inline` above a forwarding wrapper function or constant so `go fix` inlines every call site into its replacement across the repo:

```go
//go:fix inline
func OldHelper(ctx context.Context, id string) error {
    return nibpkg.NewHelper(ctx, id)
}
```

```powershell
go fix ./...
```

Go 1.26+ `go fix` is built on `go/analysis` and also runs modernizers (`any`, `minmax`, `mapsloop`, `rangeint`, etc.). Run `gopls imports -w` on modified files afterward if needed.

### `eg` / `gopatch` / `go/analysis` — Higher-Power Rewrites

- **`eg`** (`golang.org/x/tools/cmd/eg`): type-aware, example-based (`before`/`after` template) single-expression rewrites when `gofmt -r` would match unrelated types.
- **`gopatch`** (`github.com/uber-go/gopatch`): statement-level, import-aware patches useful during multi-step migrations where intermediate states do not fully compile.
- **`go/analysis` + `SuggestedFixes`**: bespoke, `.golden`-testable AST rewriters (`analysistest.RunWithSuggestedFixes`) when none of the above suffice. Use `github.com/dave/dst` if comment preservation is critical.

**Never use `sed` or regex replace for structural Go refactors** — they have no grammar awareness and corrupt string literals and comments.

## 3. Orphaned Code & Dependency Inspection

```powershell
# Inspect direct imports of a package (useful for cycle & nib/ boundary planning)
go list -f '{{.ImportPath}} -> {{.Imports}}' ./nib/...

# Find functions orphaned after a removal-heavy refactor (install: golang.org/x/tools/cmd/deadcode)
deadcode ./...
deadcode -test ./...                 # includes test binaries
deadcode -whylive=FuncName ./...     # shortest reachability path
```

*(Note: `deadcode` uses RTA and cannot see reflection/`go:linkname`/assembly — treat hits as strong hints, not proofs.)*

## 4. `sofa` Verification Gates

Run these after every refactoring step before committing:

```powershell
# Fast compile + static check
go build ./...
go vet ./...

# Enforce nib/ substrate dependency boundary (no upward imports into sofa internals)
go run ./cmd/nibboundary ./nib/...

# Portable repo-wide quality gate: gofmt, go vet, nibboundary, and go test ./... -count=1
go run scripts/check-go-quality.go
```

For targeted iteration or specialized checks:

```powershell
go test -run TestName ./pkg/...
go test -race ./pkg/...
go test -covermode=atomic -coverpkg=./... -coverprofile=cover.out ./pkg/...
go tool cover -func=cover.out
```
