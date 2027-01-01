package hookspurity

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

const (
	codeConcurrency = "HP001"
	codeExternalIO  = "HP002"
	codeMutableVar  = "HP003"
	codeNonDetCall  = "HP004"
	codeServiceType = "HP005"
)

// Analyzer enforces deterministic domain purity in r42 Actor and phase-gate packages.
var Analyzer = &analysis.Analyzer{
	Name: "hookspurity",
	Doc:  "checks r42 pure domain packages and generated Actor/state-machine logic.go adapters",
	Run:  run,
}

type targetKind int

const (
	targetNone targetKind = iota
	targetDomain
	targetGeneratedLogic
)

type fileChecker struct {
	pass        *analysis.Pass
	targetFiles []*ast.File
}

func run(pass *analysis.Pass) (any, error) {
	kind := classifyTargetPackage(pass.Pkg.Name(), pass.Pkg.Path())
	if kind == targetNone {
		return nil, nil
	}

	targetFiles := collectTargetFiles(pass, kind)
	if len(targetFiles) == 0 {
		return nil, nil
	}

	checker := &fileChecker{pass: pass, targetFiles: targetFiles}
	checker.checkImports()
	checker.checkConcurrencyPrimitives()
	checker.checkPackageGlobals()
	checker.checkNondeterministicCalls()
	checker.checkServiceStructs()
	return nil, nil
}

func classifyTargetPackage(pkgName, pkgPath string) targetKind {
	if strings.HasSuffix(pkgName, "_test") {
		return targetNone
	}
	if isDomainPackagePath(pkgPath) {
		return targetDomain
	}
	if isGeneratedLogicPackagePath(pkgPath) {
		return targetGeneratedLogic
	}
	return targetNone
}

func isDomainPackagePath(pkgPath string) bool {
	segments := strings.Split(pkgPath, "/")
	for index := range len(segments) {
		if segments[index] != "internal" || index+1 >= len(segments) {
			continue
		}
		switch segments[index+1] {
		case "domain":
			return true
		case "phasegate":
			if index+2 < len(segments) && segments[index+2] == "domain" {
				return true
			}
		case "actor":
			for domainIndex := index + 2; domainIndex < len(segments); domainIndex++ {
				if segments[domainIndex] == "domain" {
					return true
				}
			}
		}
	}
	return false
}

func isGeneratedLogicPackagePath(pkgPath string) bool {
	segments := strings.Split(pkgPath, "/")
	for index := range len(segments) {
		if segments[index] != "internal" || index+2 >= len(segments) {
			continue
		}
		switch segments[index+1] {
		case "actor":
			if segments[index+2] == "gen" && index+3 == len(segments)-1 {
				return true
			}
		case "phasegate":
			if segments[index+2] == "gen" && index+3 == len(segments) {
				return true
			}
		}
	}
	return false
}

func collectTargetFiles(pass *analysis.Pass, kind targetKind) []*ast.File {
	files := make([]*ast.File, 0, len(pass.Files))
	for _, file := range pass.Files {
		if isTestSourceFile(pass, file) {
			continue
		}
		base := filepath.Base(pass.Fset.Position(file.Pos()).Filename)
		switch kind {
		case targetDomain:
			files = append(files, file)
		case targetGeneratedLogic:
			if base != "logic.go" || isExplicitGeneratedFilename(base) || isGeneratedFile(file) {
				continue
			}
			files = append(files, file)
		}
	}
	return files
}

func isTestSourceFile(pass *analysis.Pass, file *ast.File) bool {
	base := filepath.Base(pass.Fset.Position(file.Pos()).Filename)
	return strings.HasSuffix(base, "_test.go") || base == "_testmain.go" || strings.HasSuffix(file.Name.Name, "_test")
}

func nonTestPackageFiles(pass *analysis.Pass) []*ast.File {
	files := make([]*ast.File, 0, len(pass.Files))
	for _, file := range pass.Files {
		if isTestSourceFile(pass, file) {
			continue
		}
		files = append(files, file)
	}
	return files
}

func isExplicitGeneratedFilename(name string) bool {
	return strings.HasSuffix(name, "_actor.gen.go") || strings.HasSuffix(name, "_machine.gen.go")
}

func isGeneratedFile(file *ast.File) bool {
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if comment.Pos() >= file.Package {
				return false
			}
			if strings.HasPrefix(comment.Text, "// Code generated ") && strings.HasSuffix(comment.Text, " DO NOT EDIT.") {
				return true
			}
		}
	}
	return false
}

// ClassifyImportViolation returns the hookspurity rule code for a forbidden import path.
func ClassifyImportViolation(importPath string) string {
	if isConcurrencyImportPath(importPath) {
		return codeConcurrency
	}
	if isExternalIORuntimeImportPath(importPath) {
		return codeExternalIO
	}
	return ""
}

func isConcurrencyImportPath(importPath string) bool {
	return importPath == "sync" ||
		strings.HasPrefix(importPath, "sync/") ||
		importPath == "golang.org/x/sync" ||
		strings.HasPrefix(importPath, "golang.org/x/sync/")
}

func isExternalIORuntimeImportPath(importPath string) bool {
	switch importPath {
	case "net/url", "net/netip", "log/slog":
		return false
	}
	if importPath == "context" ||
		importPath == "os" || strings.HasPrefix(importPath, "os/") ||
		importPath == "syscall" ||
		importPath == "unsafe" ||
		importPath == "reflect" ||
		importPath == "net" || strings.HasPrefix(importPath, "net/") ||
		importPath == "io/fs" ||
		importPath == "io/ioutil" ||
		importPath == "path/filepath" ||
		importPath == "database/sql" || strings.HasPrefix(importPath, "database/") ||
		importPath == "plugin" ||
		importPath == "runtime" || strings.HasPrefix(importPath, "runtime/") ||
		importPath == "hash/maphash" ||
		importPath == "log" ||
		importPath == "github.com/dapr" || strings.HasPrefix(importPath, "github.com/dapr/") {
		return true
	}
	return isForbiddenNibRuntimePath(importPath)
}

func isForbiddenNibRuntimePath(importPath string) bool {
	trees := [...]string{
		"actorrt",
		"daprhost",
		"actor/relay",
		"client",
		"blob",
		"turnrt",
		"sandbox",
		"harness",
	}
	for _, tree := range trees {
		needle := "/nib/" + tree
		if strings.HasSuffix(importPath, needle) || strings.Contains(importPath, needle+"/") {
			return true
		}
	}
	return false
}

func (checker *fileChecker) checkImports() {
	for _, file := range checker.targetFiles {
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			code := ClassifyImportViolation(importPath)
			if code == "" {
				continue
			}
			checker.pass.Reportf(spec.Path.Pos(), "%s", importViolationMessage(code, importPath))
		}
	}
}

func importViolationMessage(code, importPath string) string {
	switch code {
	case codeConcurrency:
		return fmt.Sprintf("[%s] import %q uses a concurrency primitive; fix: remove it and keep domain logic sequential and deterministic", code, importPath)
	case codeExternalIO:
		return fmt.Sprintf("[%s] import %q crosses an external I/O or runtime boundary; fix: inject pure values and perform I/O outside the domain package", code, importPath)
	default:
		return fmt.Sprintf("[%s] forbidden import %q; fix: remove it from the domain package", code, importPath)
	}
}

func (checker *fileChecker) checkConcurrencyPrimitives() {
	for _, file := range checker.targetFiles {
		ast.Inspect(file, func(node ast.Node) bool {
			switch typed := node.(type) {
			case *ast.GoStmt:
				checker.pass.Reportf(typed.Pos(), "[%s] goroutines are forbidden in pure domain code; fix: run work sequentially and move concurrency to the runtime boundary", codeConcurrency)
			case *ast.ChanType:
				checker.pass.Reportf(typed.Pos(), "[%s] channels are forbidden in pure domain code; fix: pass values directly through deterministic functions", codeConcurrency)
			case *ast.SelectStmt:
				checker.pass.Reportf(typed.Pos(), "[%s] select statements are forbidden in pure domain code; fix: remove channel coordination from the domain layer", codeConcurrency)
			case *ast.SendStmt:
				checker.pass.Reportf(typed.Pos(), "[%s] channel sends are forbidden in pure domain code; fix: return values directly instead of sending on channels", codeConcurrency)
			case *ast.UnaryExpr:
				if typed.Op == token.ARROW {
					checker.pass.Reportf(typed.Pos(), "[%s] channel receives are forbidden in pure domain code; fix: accept plain values and keep domain functions deterministic", codeConcurrency)
				}
			}
			return true
		})
	}
}

func (checker *fileChecker) checkPackageGlobals() {
	sentinels := make(map[types.Object]string)
	for _, file := range checker.targetFiles {
		for _, declaration := range file.Decls {
			genDecl, ok := declaration.(*ast.GenDecl)
			if !ok || genDecl.Tok != token.VAR {
				continue
			}
			for _, specNode := range genDecl.Specs {
				spec, ok := specNode.(*ast.ValueSpec)
				if !ok {
					continue
				}
				if isPureSentinelVar(spec, checker.pass.TypesInfo) {
					if object := checker.pass.TypesInfo.Defs[spec.Names[0]]; object != nil {
						sentinels[object] = spec.Names[0].Name
					}
					continue
				}
				checker.pass.Reportf(spec.Pos(), "[%s] package-level var %s is mutable or has side-effecting initialization; fix: remove package state or use only `var ErrX = errors.New(\"...\")` sentinels", codeMutableVar, declaredNames(spec.Names))
			}
		}
	}
	if len(sentinels) == 0 {
		return
	}
	for _, file := range checker.targetFiles {
		ast.Inspect(file, func(node ast.Node) bool {
			switch typed := node.(type) {
			case *ast.AssignStmt:
				for _, lhs := range typed.Lhs {
					checker.reportSentinelReference(lhs, lhs.Pos(), "reassigned", sentinels)
				}
			case *ast.RangeStmt:
				if typed.Tok != token.ASSIGN {
					break
				}
				checker.reportSentinelReference(typed.Key, typed.Key.Pos(), "reassigned by a range statement", sentinels)
				if typed.Value != nil {
					checker.reportSentinelReference(typed.Value, typed.Value.Pos(), "reassigned by a range statement", sentinels)
				}
			case *ast.UnaryExpr:
				if typed.Op == token.AND {
					checker.reportSentinelReference(typed.X, typed.Pos(), "addressed with &", sentinels)
				}
			}
			return true
		})
	}
}

func isPureSentinelVar(spec *ast.ValueSpec, info *types.Info) bool {
	if len(spec.Names) != 1 || len(spec.Values) != 1 || !isSentinelName(spec.Names[0].Name) {
		return false
	}
	call, ok := spec.Values[0].(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || call.Ellipsis.IsValid() {
		return false
	}
	arg, ok := call.Args[0].(*ast.BasicLit)
	if !ok || arg.Kind != token.STRING {
		return false
	}
	callee := typeutil.StaticCallee(info, call)
	if callee == nil || callee.Pkg() == nil || callee.Pkg().Path() != "errors" || callee.Name() != "New" {
		return false
	}
	signature, ok := callee.Type().(*types.Signature)
	return ok && signature.Recv() == nil
}

func isSentinelName(name string) bool {
	return (strings.HasPrefix(name, "Err") && len(name) > len("Err")) ||
		(strings.HasPrefix(name, "err") && len(name) > len("err"))
}

func declaredNames(names []*ast.Ident) string {
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name.Name)
	}
	return strings.Join(parts, ", ")
}

func (checker *fileChecker) reportSentinelReference(expr ast.Expr, pos token.Pos, action string, sentinels map[types.Object]string) {
	identifier, ok := unwrapParenExpr(expr).(*ast.Ident)
	if !ok {
		return
	}
	object := checker.pass.TypesInfo.Uses[identifier]
	name, ok := sentinels[object]
	if !ok {
		return
	}
	checker.pass.Reportf(pos, "[%s] sentinel error %s must remain immutable and must not be %s; fix: keep sentinel errors read-only", codeMutableVar, name, action)
}

func (checker *fileChecker) checkNondeterministicCalls() {
	for _, file := range checker.targetFiles {
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if selector, ok := unwrapParenExpr(call.Fun).(*ast.SelectorExpr); ok && isCryptoRandReaderExpr(selector.X, checker.pass.TypesInfo) {
				checker.pass.Reportf(call.Pos(), "[%s] method call on crypto/rand.Reader is nondeterministic; fix: inject random bytes from the runtime boundary and keep domain functions pure", codeNonDetCall)
				return true
			}
			callee := typeutil.StaticCallee(checker.pass.TypesInfo, call)
			if callee == nil {
				return true
			}
			signature, ok := callee.Type().(*types.Signature)
			if !ok || signature.Recv() != nil || callee.Pkg() == nil {
				return true
			}
			packagePath := callee.Pkg().Path()
			switch packagePath {
			case "time":
				if isForbiddenTimeFunction(callee.Name()) {
					checker.pass.Reportf(call.Pos(), "[%s] call to time.%s is nondeterministic; fix: inject clock values or use pure time.Time arithmetic", codeNonDetCall, callee.Name())
				}
			case "math/rand", "math/rand/v2", "crypto/rand":
				checker.pass.Reportf(call.Pos(), "[%s] call to %s.%s is nondeterministic; fix: inject deterministic values or perform randomness outside the domain", codeNonDetCall, packagePath, callee.Name())
			}
			return true
		})
	}
}

func isCryptoRandReaderExpr(expr ast.Expr, info *types.Info) bool {
	var object types.Object
	switch typed := unwrapParenExpr(expr).(type) {
	case *ast.SelectorExpr:
		object = info.Uses[typed.Sel]
	case *ast.Ident:
		object = info.Uses[typed]
	default:
		return false
	}
	reader, ok := object.(*types.Var)
	if !ok || reader.Pkg() == nil {
		return false
	}
	return reader.Pkg().Path() == "crypto/rand" && reader.Name() == "Reader"
}

func isForbiddenTimeFunction(name string) bool {
	switch name {
	case "Now", "Since", "Until", "Sleep", "After", "Tick", "AfterFunc", "NewTimer", "NewTicker":
		return true
	default:
		return false
	}
}

type structDeclaration struct {
	typeName   *types.TypeName
	structType *ast.StructType
}

func (checker *fileChecker) checkServiceStructs() {
	structDeclarations := checker.collectStructDeclarations()
	if len(structDeclarations) == 0 {
		return
	}
	knownStructs := make(map[*types.TypeName]struct{}, len(structDeclarations))
	for _, declaration := range structDeclarations {
		knownStructs[declaration.typeName] = struct{}{}
	}
	serviceStructs := checker.collectServiceStructs(knownStructs)
	if len(serviceStructs) == 0 {
		return
	}

	for _, declaration := range structDeclarations {
		if !serviceStructs[declaration.typeName] {
			continue
		}
		for _, field := range declaration.structType.Fields.List {
			fieldType := checker.pass.TypesInfo.TypeOf(field.Type)
			if fieldType == nil || !isAllowedServiceFieldType(fieldType, make(map[*types.TypeName]bool)) {
				checker.pass.Reportf(field.Pos(), "[%s] service struct %s field %s must be a scalar, *slog.Logger, fixed array, or nested pure value struct; fix: use a value receiver or free function for data structures", codeServiceType, declaration.typeName.Name(), fieldDisplayName(field))
			}
		}
	}

	for _, file := range checker.targetFiles {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Recv == nil || function.Body == nil {
				continue
			}
			receiverType := receiverTypeName(function.Recv, checker.pass.TypesInfo)
			if receiverType == nil || !serviceStructs[receiverType] {
				continue
			}
			receiverObjects := receiverVariableObjects(function.Recv, checker.pass.TypesInfo)
			if len(receiverObjects) == 0 {
				continue
			}
			checker.checkServiceMethodBody(function.Body, receiverObjects)
		}
	}
}

func (checker *fileChecker) collectStructDeclarations() []structDeclaration {
	var declarations []structDeclaration
	for _, file := range checker.targetFiles {
		for _, declaration := range file.Decls {
			genDecl, ok := declaration.(*ast.GenDecl)
			if !ok || genDecl.Tok != token.TYPE {
				continue
			}
			for _, specNode := range genDecl.Specs {
				spec, ok := specNode.(*ast.TypeSpec)
				if !ok || spec.Assign.IsValid() {
					continue
				}
				structType, ok := spec.Type.(*ast.StructType)
				if !ok {
					continue
				}
				typeName, ok := checker.pass.TypesInfo.Defs[spec.Name].(*types.TypeName)
				if !ok {
					continue
				}
				declarations = append(declarations, structDeclaration{typeName: typeName, structType: structType})
			}
		}
	}
	return declarations
}

func (checker *fileChecker) collectServiceStructs(knownStructs map[*types.TypeName]struct{}) map[*types.TypeName]bool {
	serviceStructs := make(map[*types.TypeName]bool)
	for _, file := range nonTestPackageFiles(checker.pass) {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Recv == nil {
				continue
			}
			receiverType, pointer := receiverTypeNameAndPointer(function.Recv, checker.pass.TypesInfo)
			if !pointer || receiverType == nil {
				continue
			}
			if _, ok := knownStructs[receiverType]; ok {
				serviceStructs[receiverType] = true
			}
		}
	}
	return serviceStructs
}

func receiverTypeName(recv *ast.FieldList, info *types.Info) *types.TypeName {
	typeName, _ := receiverTypeNameAndPointer(recv, info)
	return typeName
}

func receiverTypeNameAndPointer(recv *ast.FieldList, info *types.Info) (*types.TypeName, bool) {
	if recv == nil || len(recv.List) == 0 {
		return nil, false
	}
	receiverType := info.TypeOf(recv.List[0].Type)
	if receiverType == nil {
		return nil, false
	}
	receiverType = types.Unalias(receiverType)
	pointer := false
	if pointerType, ok := receiverType.(*types.Pointer); ok {
		pointer = true
		receiverType = types.Unalias(pointerType.Elem())
	}
	named, ok := receiverType.(*types.Named)
	if !ok {
		return nil, false
	}
	return named.Obj(), pointer
}

func receiverVariableObjects(recv *ast.FieldList, info *types.Info) map[types.Object]struct{} {
	objects := make(map[types.Object]struct{})
	for _, field := range recv.List {
		for _, name := range field.Names {
			if name.Name == "_" {
				continue
			}
			if object := info.Defs[name]; object != nil {
				objects[object] = struct{}{}
			}
		}
	}
	return objects
}

func fieldDisplayName(field *ast.Field) string {
	if len(field.Names) == 0 {
		return "embedded"
	}
	names := make([]string, 0, len(field.Names))
	for _, name := range field.Names {
		names = append(names, name.Name)
	}
	return strings.Join(names, ", ")
}

func isAllowedServiceFieldType(fieldType types.Type, seen map[*types.TypeName]bool) bool {
	fieldType = types.Unalias(fieldType)
	switch typed := fieldType.(type) {
	case *types.Basic:
		return typed.Info()&(types.IsBoolean|types.IsInteger|types.IsFloat|types.IsComplex|types.IsString) != 0
	case *types.Pointer:
		return isSlogLoggerType(typed.Elem())
	case *types.Array:
		return isAllowedServiceFieldType(typed.Elem(), seen)
	case *types.Struct:
		return isAllowedServiceStruct(typed, seen)
	case *types.Named:
		if seen[typed.Obj()] {
			return false
		}
		seen[typed.Obj()] = true
		defer delete(seen, typed.Obj())
		return isAllowedNamedServiceField(typed.Underlying(), seen)
	default:
		return false
	}
}

func isAllowedNamedServiceField(underlying types.Type, seen map[*types.TypeName]bool) bool {
	switch typed := underlying.(type) {
	case *types.Basic:
		return typed.Info()&(types.IsBoolean|types.IsInteger|types.IsFloat|types.IsComplex|types.IsString) != 0
	case *types.Array:
		return isAllowedServiceFieldType(typed.Elem(), seen)
	case *types.Struct:
		return isAllowedServiceStruct(typed, seen)
	default:
		return false
	}
}

func isAllowedServiceStruct(structType *types.Struct, seen map[*types.TypeName]bool) bool {
	for index := 0; index < structType.NumFields(); index++ {
		if !isAllowedServiceFieldType(structType.Field(index).Type(), seen) {
			return false
		}
	}
	return true
}

func isSlogLoggerType(fieldType types.Type) bool {
	named, ok := types.Unalias(fieldType).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "log/slog" && named.Obj().Name() == "Logger"
}

func (checker *fileChecker) checkServiceMethodBody(body *ast.BlockStmt, receiverObjects map[types.Object]struct{}) {
	ast.Inspect(body, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.AssignStmt:
			for _, lhs := range typed.Lhs {
				checker.reportReceiverFieldAccess(lhs, lhs.Pos(), "write to a receiver field", receiverObjects)
			}
		case *ast.IncDecStmt:
			checker.reportReceiverFieldAccess(typed.X, typed.X.Pos(), "mutate a receiver field", receiverObjects)
		case *ast.RangeStmt:
			if typed.Tok == token.ASSIGN {
				checker.reportReceiverFieldAccess(typed.Key, typed.Key.Pos(), "assign to a receiver field", receiverObjects)
				if typed.Value != nil {
					checker.reportReceiverFieldAccess(typed.Value, typed.Value.Pos(), "assign to a receiver field", receiverObjects)
				}
			}
		case *ast.UnaryExpr:
			if typed.Op == token.AND {
				checker.reportReceiverFieldAccess(typed.X, typed.Pos(), "take the address of a receiver field", receiverObjects)
			}
		}
		return true
	})
}

func (checker *fileChecker) reportReceiverFieldAccess(expr ast.Expr, pos token.Pos, action string, receiverObjects map[types.Object]struct{}) {
	if !exprIsReceiverField(expr, checker.pass.TypesInfo, receiverObjects) {
		return
	}
	checker.pass.Reportf(pos, "[%s] service methods must not %s; fix: keep service methods read-only and return updated values", codeServiceType, action)
}

func exprIsReceiverField(expr ast.Expr, info *types.Info, receiverObjects map[types.Object]struct{}) bool {
	expr = unwrapParenExpr(expr)
	switch typed := expr.(type) {
	case *ast.SelectorExpr:
		return exprRootsAtReceiver(typed.X, info, receiverObjects)
	case *ast.IndexExpr:
		return exprIsReceiverField(typed.X, info, receiverObjects)
	case *ast.IndexListExpr:
		return exprIsReceiverField(typed.X, info, receiverObjects)
	case *ast.SliceExpr:
		return exprIsReceiverField(typed.X, info, receiverObjects)
	case *ast.StarExpr:
		return exprIsReceiverField(typed.X, info, receiverObjects)
	default:
		return false
	}
}

func exprRootsAtReceiver(expr ast.Expr, info *types.Info, receiverObjects map[types.Object]struct{}) bool {
	expr = unwrapParenExpr(expr)
	switch typed := expr.(type) {
	case *ast.Ident:
		_, ok := receiverObjects[info.Uses[typed]]
		return ok
	case *ast.SelectorExpr:
		return exprRootsAtReceiver(typed.X, info, receiverObjects)
	case *ast.IndexExpr:
		return exprRootsAtReceiver(typed.X, info, receiverObjects)
	case *ast.IndexListExpr:
		return exprRootsAtReceiver(typed.X, info, receiverObjects)
	case *ast.SliceExpr:
		return exprRootsAtReceiver(typed.X, info, receiverObjects)
	case *ast.StarExpr:
		return exprRootsAtReceiver(typed.X, info, receiverObjects)
	case *ast.UnaryExpr:
		return typed.Op == token.AND && exprRootsAtReceiver(typed.X, info, receiverObjects)
	default:
		return false
	}
}

func unwrapParenExpr(expr ast.Expr) ast.Expr {
	for {
		paren, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = paren.X
	}
}
