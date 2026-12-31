# Structural Constraints: Import Cycles, Package Boundaries & Gradual Type Moves

Go enforces package DAGs and type identity at compile time. This reference covers the structural rules that matter most when splitting packages or extracting reusable substrates (such as `internal/...` → `nib/...` in `sofa`).

## Breaking Import Cycles

Go compiles packages leaf-to-root; an import cycle (`X → Y → X`, direct or transitive) is a hard compile error. Fix cycles in this preference order:

| # | Strategy | Call-site cost | Best when |
| --- | --- | --- | --- |
| 1 | Consumer-side interface | None — zero call-site changes | Consumer only calls one or two methods on producer's concrete type |
| 2 | Extract shared type to a leaf package | Import path changes on both sides | Both packages genuinely need the same concrete data type |
| 3 | `internal/` package | Import path changes for shared code only | Shared code must stay hidden from external importers |
| 4 | Mediator/bridge package | New package; both sides delegate to it | Strategies 1–3 do not fit the coupling |

### 1. Consumer-Side Interface (Dependency Inversion)

First and cheapest choice. Define a narrow interface in the consuming package naming only the methods it calls. Because Go interfaces are satisfied implicitly, the producer needs zero edits and zero new imports:

```go
// package x (consumer) — no import of package y
type Storer interface {
    Store(ctx context.Context, key string, val []byte) error
}

func Process(s Storer) error { /* calls s.Store */ }
```

```go
// package y (producer) — unchanged; implicitly satisfies x.Storer
type Store struct{ /* ... */ }
func (s *Store) Store(ctx context.Context, key string, val []byte) error { /* ... */ }
```

### 2. Extract Shared Types to a Leaf Package

Pull the shared data structs/constants into a small leaf package that imports neither side. Both `x` and `y` import the leaf. Watch out for transitive pulls: check with `go list -f '{{.Imports}}'` before moving so you do not drag half the module into the leaf.

### 3. `internal/` Packages

Anything under an `internal/` directory is importable only by packages rooted at its parent directory. Use this when sibling packages need shared implementation details without widening the exported surface (e.g., `nib/internal/...` for substrate-internal helpers that `sofa` packages should not import directly).

```text
nib/
├── engine/      // imports nib/internal/wire
├── runtime/     // imports nib/internal/wire
└── internal/
    └── wire/    // invisible outside nib/
```

### 4. Mediator/Bridge Package

Last resort: a higher-level package that imports both `x` and `y` and coordinates between them, absorbing the coupling neither side should own.

## Package Boundary Design

- **Accept interfaces, return structs.** Accepting a narrow interface lets callers and tests pass fakes without importing concrete dependencies; returning a concrete struct preserves full type information so downstream callers can define their own narrow interfaces later.
- **Define interfaces where they are consumed, not where they are implemented.** This proactively prevents import cycles and keeps interfaces minimal.
- **Heuristic, not dogma.** Do not mechanically pair every struct with an interface when there is only one implementation and no test-double or cycle-breaking need.
- **Splitting a god file vs. god package.** Before creating a new package, consider `gopls codeaction -exec -w -kind=refactor.extract.toNewFile` to split declarations into a new file in the *same* package without altering the import graph.

## Moving Types Across Packages: Type Aliases for Gradual Code Repair

In Go, type identity is tied to the fully-qualified package path: `newpkg.T` and `oldpkg.T` are distinct, unassignable types even with identical fields. Moving a type without a flag-day commit uses a **real type alias** (`type Old = newpkg.New`):

```go
// Step 1 — new home (e.g. nib/foo): define the canonical type.
package foo

type Config struct {
    // ...
}
```

```go
// Step 2 — old home (e.g. internal/foo): replace declaration with a real alias.
package foo

import nibfoo "github.com/lonegunmanb/sofa/nib/foo"

// Deprecated: use nib/foo.Config instead.
type Config = nibfoo.Config
```

Migration sequence:

1. Move the real type definition (and its methods) to the new package (`nib/...`).
2. Replace the old declaration with `type Old = newpkg.New` plus `// Deprecated: use newpkg.New instead.` (for functions, leave a thin forwarding wrapper with `//go:fix inline`; for constants/vars, re-export pointing at the new package).
3. Verify `go build ./...`, `go run ./cmd/nibboundary ./nib/...`, and `go run scripts/check-go-quality.go`.
4. Migrate callers package-by-package across small, reviewable commits — both names remain 100% interchangeable throughout.
5. Once `gopls references` shows zero remaining callers of the old symbol, delete the alias/wrapper.

Go 1.24+ supports parameterized type aliases (`type Box[T any] = newpkg.Box[T]`), so the same sequence works for generic types.

## `init()`, Global State, and Package-Level Vars

`init()` ordering and mutable package-level variables create hidden coupling that does not appear in function signatures and breaks isolation during package extraction or testing:

- Refactor toward explicit construction: pass dependencies into `NewX(dep Dep)` rather than reading globals or relying on side-effect imports.
- When carving out untested code, extract a one-method consumer-side interface at the external dependency call site (DB, filesystem, clock, network) and inject it through the constructor — this creates an object seam for characterization tests and breaks concrete coupling in one move.

## Generics — When to Refactor Toward Them

- Introduce a type parameter only when the *logic* is genuinely identical across types (not merely similar). If behavior branches per type, use an interface instead of a generic with a type switch.
- Good litmus test: a generic removes an existing type assertion and keeps its constraint narrow (`comparable`, `cmp.Ordered`, or a small interface).
- Remember Go has no method-level type parameters — plan around that before refactoring fluent APIs.

## Common Mistakes

| Mistake | Fix | Why |
| --- | --- | --- |
| Moving a type with `type Old newpkg.New` (defined type) instead of `type Old = newpkg.New` | Use `=` for a real type alias | Without `=`, `Old` is a distinct type and every existing caller fails to assign/pass values across the boundary |
| Breaking a cycle by moving the producer's concrete type into the consumer | Define a narrow interface in the consumer and leave the producer untouched | Moving the concrete type usually just relocates the cycle to the producer's own dependencies |
| Moving code into `nib/` that still imports `sofa`-specific `internal/` packages | Invert the dependency via a consumer-side interface or move the leaf type first; run `go run ./cmd/nibboundary ./nib/...` | `nib/` must remain a clean, self-contained substrate free of upward `sofa` coupling |
| Deleting an alias/wrapper in the same step as moving a widely-used type | Land the alias move first, migrate callers incrementally, then delete once `gopls references` is empty | Keeps diffs small, reviewable, and easy to revert |
| Reaching for a generic on the second similar function | Wait for a third real occurrence with identical logic or an existing type assertion to eliminate | Avoids ossifying a premature abstraction around coincidental similarity |
