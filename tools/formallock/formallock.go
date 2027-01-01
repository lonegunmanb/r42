// Package formallock statically checks that positive //go:build formal tests consult proofs.lock.json before invoking TLC.
package formallock

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	tlcFunctions     = map[string]bool{"RunTLC": true, "VerifyModel": true, "ExecuteTLC": true}
	legacyLockChecks = map[string]bool{
		"VerifyCached":   true,
		"CheckLock":      true,
		"CheckProofLock": true,
		"LoadProofLock":  true,
		"ShouldSkipTLC":  true,
	}
	tlcPackageLockFunctions = map[string]bool{
		"SelectAffectedModels": true,
		"LoadLock":             true,
		"CheckDrift":           true,
		"CheckModelDrift":      true,
	}
)

type tlcType uint8

const (
	tlcTypeUnknown tlcType = iota
	tlcTypeRunner
	tlcTypeSmartRunner
)

type importTable struct {
	byName   map[string]string
	dotPaths map[string]bool
}

type funcAnalyzer struct {
	node    *funcNode
	imports importTable
	scopes  []map[string]tlcType
}

// Violation describes a positive formal test that invokes TLC without a proof-lock check.
type Violation struct {
	File   string
	Line   int
	Func   string
	Reason string
}

type funcNode struct {
	name  string
	file  string
	line  int
	calls map[string]bool
	tlc   bool
	lock  bool
}

type parsedFile struct {
	path      string
	functions map[string]*funcNode
	tests     []*funcNode
}

type packageKey struct {
	dir  string
	name string
}

type packageGroup struct {
	files []parsedFile
}

// CheckRepo scans *_test.go files under root for uncached positive //go:build formal TLC invocations.
func CheckRepo(root string) ([]Violation, error) {
	rootFS := os.DirFS(root)
	fset := token.NewFileSet()
	groups := make(map[packageKey]*packageGroup)
	err := fs.WalkDir(rootFS, ".", func(relPath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if relPath != "." && shouldSkipDir(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		name := entry.Name()
		if !strings.HasSuffix(name, "_test.go") || isIgnoredGoFile(name) {
			return nil
		}
		return collectTestFile(rootFS, relPath, fset, groups)
	})
	if err != nil {
		return nil, fmt.Errorf("scan formal tests under %s: %w", root, err)
	}
	violations, err := analyzeGroups(root, groups)
	if err != nil {
		return nil, err
	}
	sortViolations(violations)
	return violations, nil
}

// FormatViolations renders violations as `file:line: func: reason` lines.
func FormatViolations(violations []Violation) string {
	if len(violations) == 0 {
		return ""
	}
	lines := make([]string, 0, len(violations))
	for _, violation := range violations {
		lines = append(lines, fmt.Sprintf("%s:%d: %s: %s", violation.File, violation.Line, violation.Func, violation.Reason))
	}
	return strings.Join(lines, "\n")
}

func shouldSkipDir(name string) bool {
	switch name {
	case ".git", ".agents", ".specify", "testdata", "vendor", "node_modules", ".cache":
		return true
	default:
		return strings.HasPrefix(name, ".r42")
	}
}

func isIgnoredGoFile(name string) bool {
	return strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".")
}

func collectTestFile(rootFS fs.FS, relPath string, fset *token.FileSet, groups map[packageKey]*packageGroup) error {
	src, err := fs.ReadFile(rootFS, relPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", relPath, err)
	}
	file, err := parser.ParseFile(fset, relPath, src, parser.ParseComments)
	if err != nil {
		return fmt.Errorf("parse %s: %w", relPath, err)
	}
	formal, err := classifyTestFile(file)
	if err != nil {
		return fmt.Errorf("parse build constraint in %s: %w", relPath, err)
	}
	parsed := parsedFile{path: relPath, functions: make(map[string]*funcNode)}
	imports := fileImportTable(file)
	testingAliases := testingImportAliases(file)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Recv != nil {
			continue
		}
		node := buildFuncNode(relPath, fn, imports, fset)
		parsed.functions[fn.Name.Name] = node
		if formal && isTestFunction(fn, testingAliases) && !isNegativeControl(fn.Name.Name) {
			parsed.tests = append(parsed.tests, node)
		}
	}
	key := packageKey{dir: path.Dir(relPath), name: file.Name.Name}
	group := groups[key]
	if group == nil {
		group = &packageGroup{}
		groups[key] = group
	}
	group.files = append(group.files, parsed)
	return nil
}

func classifyTestFile(file *ast.File) (bool, error) {
	for _, group := range file.Comments {
		if group.Pos() > file.Package {
			break
		}
		for _, comment := range group.List {
			if !constraint.IsGoBuild(comment.Text) {
				continue
			}
			expr, err := constraint.Parse(comment.Text)
			if err != nil {
				return false, err
			}
			active := expr.Eval(isFormalTag)
			return active && !expr.Eval(isNeverTag), nil
		}
	}
	return false, nil
}

func isFormalTag(tag string) bool { return tag == "formal" }

func isNeverTag(string) bool { return false }

func analyzeGroups(root string, groups map[packageKey]*packageGroup) ([]Violation, error) {
	keys := make([]packageKey, 0, len(groups))
	for key := range keysMap(groups) {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(left, right packageKey) int {
		if order := cmp.Compare(left.dir, right.dir); order != 0 {
			return order
		}
		return cmp.Compare(left.name, right.name)
	})
	var violations []Violation
	for _, key := range keys {
		groupViolations, err := analyzeGroup(root, groups[key])
		if err != nil {
			return nil, err
		}
		violations = append(violations, groupViolations...)
	}
	return violations, nil
}

func keysMap(groups map[packageKey]*packageGroup) map[packageKey]*packageGroup {
	return groups
}

func analyzeGroup(root string, group *packageGroup) ([]Violation, error) {
	var violations []Violation
	ctx := build.Default
	ctx.BuildTags = []string{"formal"}
	for _, rootFile := range group.files {
		if len(rootFile.tests) == 0 {
			continue
		}
		functions, err := compatibleFunctions(root, rootFile.path, group, &ctx)
		if err != nil {
			return nil, err
		}
		for _, test := range rootFile.tests {
			tlc, lock := reachableFlags(test, functions)
			if tlc && !lock {
				violations = append(violations, Violation{
					File:   test.file,
					Line:   test.line,
					Func:   test.name,
					Reason: "formal TLC test does not verify proofs.lock.json before running TLC",
				})
			}
		}
	}
	return violations, nil
}

func compatibleFunctions(root, rootPath string, group *packageGroup, ctx *build.Context) (map[string]*funcNode, error) {
	functions := make(map[string]*funcNode)
	for _, file := range group.files {
		if file.path != rootPath {
			fullPath := filepath.Join(root, filepath.FromSlash(file.path))
			match, err := ctx.MatchFile(filepath.Dir(fullPath), filepath.Base(fullPath))
			if err != nil {
				return nil, fmt.Errorf("evaluate build target for %s: %w", file.path, err)
			}
			if !match {
				continue
			}
		}
		maps.Copy(functions, file.functions)
	}
	return functions, nil
}

func buildFuncNode(filePath string, fn *ast.FuncDecl, imports importTable, fset *token.FileSet) *funcNode {
	node := &funcNode{
		name:  fn.Name.Name,
		file:  filePath,
		line:  fset.Position(fn.Pos()).Line,
		calls: make(map[string]bool),
	}
	analyzer := &funcAnalyzer{node: node, imports: imports}
	analyzer.analyzeFunc(fn)
	return node
}

func fileImportTable(file *ast.File) importTable {
	table := importTable{
		byName:   make(map[string]string),
		dotPaths: make(map[string]bool),
	}
	for _, imported := range file.Imports {
		importPath, err := strconv.Unquote(imported.Path.Value)
		if err != nil {
			continue
		}
		if imported.Name == nil {
			table.byName[path.Base(importPath)] = importPath
			continue
		}
		switch imported.Name.Name {
		case "_":
		case ".":
			table.dotPaths[importPath] = true
		default:
			table.byName[imported.Name.Name] = importPath
		}
	}
	return table
}

func isTLCPackagePath(importPath string) bool {
	return path.Base(importPath) == "tlcrunner"
}

func (t importTable) isTLCPackage(name string) bool {
	return isTLCPackagePath(t.byName[name])
}

func (t importTable) hasTLCDotImport() bool {
	for importPath := range t.dotPaths {
		if isTLCPackagePath(importPath) {
			return true
		}
	}
	return false
}

func (a *funcAnalyzer) analyzeFunc(fn *ast.FuncDecl) {
	a.pushScope()
	defer a.popScope()
	a.declareFieldList(fn.Recv)
	a.declareFieldList(fn.Type.Params)
	a.declareFieldList(fn.Type.Results)
	if fn.Body != nil {
		a.walkStmt(fn.Body)
	}
}

func (a *funcAnalyzer) analyzeFuncLit(fn *ast.FuncLit) {
	a.pushScope()
	defer a.popScope()
	a.declareFieldList(fn.Type.Params)
	a.declareFieldList(fn.Type.Results)
	a.walkStmt(fn.Body)
}

func (a *funcAnalyzer) pushScope() {
	a.scopes = append(a.scopes, make(map[string]tlcType))
}

func (a *funcAnalyzer) popScope() {
	a.scopes = a.scopes[:len(a.scopes)-1]
}

func (a *funcAnalyzer) declare(name string, kind tlcType) {
	if name == "" || name == "_" {
		return
	}
	a.scopes[len(a.scopes)-1][name] = kind
}

func (a *funcAnalyzer) lookup(name string) tlcType {
	for index := range slices.Backward(a.scopes) {
		if kind, ok := a.scopes[index][name]; ok {
			return kind
		}
	}
	return tlcTypeUnknown
}

func (a *funcAnalyzer) assign(name string, kind tlcType) {
	if name == "" || name == "_" {
		return
	}
	for index := range slices.Backward(a.scopes) {
		if _, ok := a.scopes[index][name]; ok {
			if kind != tlcTypeUnknown {
				a.scopes[index][name] = kind
			}
			return
		}
	}
	if kind != tlcTypeUnknown {
		a.declare(name, kind)
	}
}

func (a *funcAnalyzer) define(name string, kind tlcType) {
	if name == "" || name == "_" {
		return
	}
	current := a.scopes[len(a.scopes)-1]
	if existing, ok := current[name]; ok {
		if existing == tlcTypeUnknown {
			current[name] = kind
		}
		return
	}
	current[name] = kind
}

func (a *funcAnalyzer) declareFieldList(list *ast.FieldList) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		kind := a.typeKind(field.Type)
		for _, name := range field.Names {
			a.declare(name.Name, kind)
		}
	}
}

func (a *funcAnalyzer) walkDecl(decl ast.Decl) {
	gen, ok := decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, rawSpec := range gen.Specs {
		switch spec := rawSpec.(type) {
		case *ast.ValueSpec:
			for _, value := range spec.Values {
				a.walkExpr(value)
			}
			if gen.Tok != token.VAR {
				continue
			}
			if spec.Type != nil {
				kind := a.typeKind(spec.Type)
				for _, name := range spec.Names {
					a.declare(name.Name, kind)
				}
				continue
			}
			if len(spec.Values) == len(spec.Names) {
				kinds := make([]tlcType, len(spec.Values))
				for index, value := range spec.Values {
					kinds[index] = a.exprKind(value)
				}
				for index, name := range spec.Names {
					a.declare(name.Name, kinds[index])
				}
				continue
			}
			if len(spec.Values) == 1 {
				kind := a.exprKind(spec.Values[0])
				for _, name := range spec.Names {
					a.declare(name.Name, kind)
				}
			}
		case *ast.TypeSpec:
			a.walkExpr(spec.Type)
		}
	}
}

func (a *funcAnalyzer) walkStmt(stmt ast.Stmt) {
	if stmt == nil {
		return
	}
	switch typed := stmt.(type) {
	case *ast.BlockStmt:
		a.pushScope()
		defer a.popScope()
		for _, inner := range typed.List {
			a.walkStmt(inner)
		}
	case *ast.DeclStmt:
		a.walkDecl(typed.Decl)
	case *ast.AssignStmt:
		a.walkAssign(typed)
	case *ast.ExprStmt:
		a.walkExpr(typed.X)
	case *ast.ReturnStmt:
		for _, result := range typed.Results {
			a.walkExpr(result)
		}
	case *ast.IfStmt:
		a.pushScope()
		defer a.popScope()
		a.walkStmt(typed.Init)
		a.walkExpr(typed.Cond)
		a.walkStmt(typed.Body)
		a.walkStmt(typed.Else)
	case *ast.ForStmt:
		a.pushScope()
		defer a.popScope()
		a.walkStmt(typed.Init)
		a.walkExpr(typed.Cond)
		a.walkStmt(typed.Post)
		a.walkStmt(typed.Body)
	case *ast.RangeStmt:
		a.pushScope()
		defer a.popScope()
		a.walkExpr(typed.X)
		if typed.Tok == token.DEFINE {
			if ident, ok := typed.Key.(*ast.Ident); ok {
				a.declare(ident.Name, tlcTypeUnknown)
			}
			if ident, ok := typed.Value.(*ast.Ident); ok {
				a.declare(ident.Name, tlcTypeUnknown)
			}
		} else {
			a.walkExpr(typed.Key)
			a.walkExpr(typed.Value)
		}
		a.walkStmt(typed.Body)
	case *ast.SwitchStmt:
		a.pushScope()
		defer a.popScope()
		a.walkStmt(typed.Init)
		a.walkExpr(typed.Tag)
		a.walkStmt(typed.Body)
	case *ast.TypeSwitchStmt:
		a.pushScope()
		defer a.popScope()
		a.walkStmt(typed.Init)
		a.walkStmt(typed.Assign)
		a.walkStmt(typed.Body)
	case *ast.SelectStmt:
		a.walkStmt(typed.Body)
	case *ast.CaseClause:
		for _, expr := range typed.List {
			a.walkExpr(expr)
		}
		a.pushScope()
		defer a.popScope()
		for _, inner := range typed.Body {
			a.walkStmt(inner)
		}
	case *ast.CommClause:
		a.pushScope()
		defer a.popScope()
		a.walkStmt(typed.Comm)
		for _, inner := range typed.Body {
			a.walkStmt(inner)
		}
	case *ast.GoStmt:
		a.walkExpr(typed.Call)
	case *ast.DeferStmt:
		a.walkExpr(typed.Call)
	case *ast.SendStmt:
		a.walkExpr(typed.Chan)
		a.walkExpr(typed.Value)
	case *ast.IncDecStmt:
		a.walkExpr(typed.X)
	case *ast.LabeledStmt:
		a.walkStmt(typed.Stmt)
	}
}

func (a *funcAnalyzer) walkAssign(stmt *ast.AssignStmt) {
	for _, rhs := range stmt.Rhs {
		a.walkExpr(rhs)
	}
	for _, lhs := range stmt.Lhs {
		a.walkExpr(lhs)
	}
	if len(stmt.Lhs) != len(stmt.Rhs) {
		if stmt.Tok == token.DEFINE {
			current := a.scopes[len(a.scopes)-1]
			for _, lhs := range stmt.Lhs {
				ident, ok := lhs.(*ast.Ident)
				if !ok || ident.Name == "_" {
					continue
				}
				if _, exists := current[ident.Name]; !exists {
					current[ident.Name] = tlcTypeUnknown
				}
			}
		}
		return
	}
	kinds := make([]tlcType, len(stmt.Lhs))
	for index, rhs := range stmt.Rhs {
		kinds[index] = a.exprKind(rhs)
	}
	for index, lhs := range stmt.Lhs {
		ident, ok := lhs.(*ast.Ident)
		if !ok || ident.Name == "_" {
			continue
		}
		switch stmt.Tok {
		case token.DEFINE:
			a.define(ident.Name, kinds[index])
		case token.ASSIGN:
			a.assign(ident.Name, kinds[index])
		}
	}
}

func (a *funcAnalyzer) walkExpr(expr ast.Expr) {
	if expr == nil {
		return
	}
	switch typed := expr.(type) {
	case *ast.CallExpr:
		a.walkExpr(typed.Fun)
		for _, arg := range typed.Args {
			a.walkExpr(arg)
		}
		callee := unwrapCallFun(typed.Fun)
		if isTLCCall(callee, a) {
			a.node.tlc = true
		}
		if isLockCheckCall(callee, a) {
			a.node.lock = true
		}
		if ident, ok := callee.(*ast.Ident); ok {
			a.node.calls[ident.Name] = true
		}
	case *ast.FuncLit:
		a.analyzeFuncLit(typed)
	case *ast.SelectorExpr:
		a.walkExpr(typed.X)
	case *ast.ParenExpr:
		a.walkExpr(typed.X)
	case *ast.StarExpr:
		a.walkExpr(typed.X)
	case *ast.UnaryExpr:
		a.walkExpr(typed.X)
	case *ast.BinaryExpr:
		a.walkExpr(typed.X)
		a.walkExpr(typed.Y)
	case *ast.IndexExpr:
		a.walkExpr(typed.X)
		a.walkExpr(typed.Index)
	case *ast.IndexListExpr:
		a.walkExpr(typed.X)
		for _, index := range typed.Indices {
			a.walkExpr(index)
		}
	case *ast.SliceExpr:
		a.walkExpr(typed.X)
		a.walkExpr(typed.Low)
		a.walkExpr(typed.High)
		a.walkExpr(typed.Max)
	case *ast.TypeAssertExpr:
		a.walkExpr(typed.X)
	case *ast.CompositeLit:
		a.walkExpr(typed.Type)
		for _, element := range typed.Elts {
			a.walkExpr(element)
		}
	case *ast.KeyValueExpr:
		a.walkExpr(typed.Key)
		a.walkExpr(typed.Value)
	case *ast.ArrayType:
		a.walkExpr(typed.Len)
		a.walkExpr(typed.Elt)
	case *ast.MapType:
		a.walkExpr(typed.Key)
		a.walkExpr(typed.Value)
	case *ast.ChanType:
		a.walkExpr(typed.Value)
	case *ast.Ellipsis:
		a.walkExpr(typed.Elt)
	}
}

func (a *funcAnalyzer) typeKind(expr ast.Expr) tlcType {
	switch typed := expr.(type) {
	case *ast.ParenExpr:
		return a.typeKind(typed.X)
	case *ast.StarExpr:
		return a.typeKind(typed.X)
	case *ast.Ellipsis:
		return a.typeKind(typed.Elt)
	case *ast.SelectorExpr:
		identifier, ok := typed.X.(*ast.Ident)
		if !ok || !a.imports.isTLCPackage(identifier.Name) {
			return tlcTypeUnknown
		}
		return tlcNamedTypeKind(typed.Sel.Name)
	case *ast.Ident:
		if !a.imports.hasTLCDotImport() {
			return tlcTypeUnknown
		}
		return tlcNamedTypeKind(typed.Name)
	default:
		return tlcTypeUnknown
	}
}

func (a *funcAnalyzer) exprKind(expr ast.Expr) tlcType {
	switch typed := expr.(type) {
	case *ast.ParenExpr:
		return a.exprKind(typed.X)
	case *ast.UnaryExpr:
		if typed.Op == token.AND {
			return a.exprKind(typed.X)
		}
	case *ast.StarExpr:
		return a.exprKind(typed.X)
	case *ast.CompositeLit:
		return a.typeKind(typed.Type)
	case *ast.CallExpr:
		if ident, ok := typed.Fun.(*ast.Ident); ok && ident.Name == "new" && len(typed.Args) == 1 {
			return a.typeKind(typed.Args[0])
		}
	case *ast.Ident:
		return a.lookup(typed.Name)
	}
	return tlcTypeUnknown
}

func tlcNamedTypeKind(name string) tlcType {
	switch name {
	case "Runner":
		return tlcTypeRunner
	case "SmartRunner":
		return tlcTypeSmartRunner
	default:
		return tlcTypeUnknown
	}
}

func unwrapCallFun(expr ast.Expr) ast.Expr {
	for {
		switch typed := expr.(type) {
		case *ast.ParenExpr:
			expr = typed.X
		case *ast.IndexExpr:
			expr = typed.X
		case *ast.IndexListExpr:
			expr = typed.X
		default:
			return expr
		}
	}
}

func testingImportAliases(file *ast.File) map[string]bool {
	aliases := make(map[string]bool)
	for _, imported := range file.Imports {
		importPath, err := strconv.Unquote(imported.Path.Value)
		if err != nil || importPath != "testing" {
			continue
		}
		if imported.Name == nil {
			aliases["testing"] = true
			continue
		}
		if imported.Name.Name != "_" {
			aliases[imported.Name.Name] = true
		}
	}
	return aliases
}

func isTLCCall(fun ast.Expr, resolver *funcAnalyzer) bool {
	switch callee := fun.(type) {
	case *ast.Ident:
		return tlcFunctions[callee.Name]
	case *ast.SelectorExpr:
		if tlcFunctions[callee.Sel.Name] {
			return true
		}
		switch callee.Sel.Name {
		case "Run":
			identifier, ok := callee.X.(*ast.Ident)
			return ok && resolver.imports.isTLCPackage(identifier.Name)
		case "Verify":
			return resolver.exprKind(callee.X) == tlcTypeRunner
		default:
			return false
		}
	default:
		return false
	}
}

func isLockCheckCall(fun ast.Expr, resolver *funcAnalyzer) bool {
	switch callee := fun.(type) {
	case *ast.Ident:
		if legacyLockChecks[callee.Name] {
			return true
		}
		return resolver.imports.hasTLCDotImport() && tlcPackageLockFunctions[callee.Name]
	case *ast.SelectorExpr:
		if legacyLockChecks[callee.Sel.Name] {
			return true
		}
		if callee.Sel.Name == "Execute" {
			return resolver.exprKind(callee.X) == tlcTypeSmartRunner
		}
		if !tlcPackageLockFunctions[callee.Sel.Name] {
			return false
		}
		identifier, ok := callee.X.(*ast.Ident)
		return ok && resolver.imports.isTLCPackage(identifier.Name)
	default:
		return false
	}
}

func isTestFunction(fn *ast.FuncDecl, testingAliases map[string]bool) bool {
	if fn.Recv != nil || !isTestName(fn.Name.Name) {
		return false
	}
	if fn.Type.Results != nil && len(fn.Type.Results.List) > 0 {
		return false
	}
	params := fn.Type.Params
	if params == nil || len(params.List) != 1 || len(params.List[0].Names) > 1 {
		return false
	}
	return isTestingTPointer(params.List[0].Type, testingAliases)
}

func isTestName(name string) bool {
	if !strings.HasPrefix(name, "Test") {
		return false
	}
	if len(name) == len("Test") {
		return true
	}
	first, _ := utf8.DecodeRuneInString(name[len("Test"):])
	return !unicode.IsLower(first)
}

func isTestingTPointer(expr ast.Expr, aliases map[string]bool) bool {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch typed := star.X.(type) {
	case *ast.SelectorExpr:
		pkg, ok := typed.X.(*ast.Ident)
		return ok && aliases[pkg.Name] && typed.Sel.Name == "T"
	case *ast.Ident:
		return aliases["."] && typed.Name == "T"
	default:
		return false
	}
}

func isNegativeControl(name string) bool {
	return strings.Contains(name, "NegativeControl") || strings.Contains(name, "Mutation") || strings.Contains(name, "FailsOn")
}

func reachableFlags(start *funcNode, functions map[string]*funcNode) (tlc, lock bool) {
	visited := make(map[*funcNode]bool, len(functions))
	var walk func(*funcNode)
	walk = func(node *funcNode) {
		if node == nil || visited[node] {
			return
		}
		visited[node] = true
		tlc = tlc || node.tlc
		lock = lock || node.lock
		for callee := range node.calls {
			walk(functions[callee])
		}
	}
	walk(start)
	return tlc, lock
}

func sortViolations(violations []Violation) {
	slices.SortFunc(violations, func(left, right Violation) int {
		if order := cmp.Compare(left.File, right.File); order != 0 {
			return order
		}
		if order := cmp.Compare(left.Line, right.Line); order != 0 {
			return order
		}
		return cmp.Compare(left.Func, right.Func)
	})
}
