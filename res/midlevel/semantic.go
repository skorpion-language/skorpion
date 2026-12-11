package midlevel

import (
	"fmt"
	"skrp/res/debug"
	"skrp/res/errors"
	"skrp/res/front"
	"skrp/res/utils"
	"strconv"
	"strings"
)

type SemanticAnalyzer struct {
	GlobalScope     *Scope
	CurrentScope    *Scope
	CurrentFunction *front.Function
	CurrentFile     string
	Program         *front.Program
	Errors          []errors.SkorpionError
	ImportedFuncs   map[string]*front.Function
	ImportManager   *front.ImportManager
	ErrorTypes      map[string]*front.ErrorDecl
	IsLibrary       bool
	LoopDepth       int
}

func NewSemanticAnalyzer(prog *front.Program) *SemanticAnalyzer {
	return &SemanticAnalyzer{
		Program:       prog,
		GlobalScope:   NewScope(nil, true),
		ImportedFuncs: make(map[string]*front.Function),
		ImportManager: nil,
		ErrorTypes:    make(map[string]*front.ErrorDecl),
	}
}

func (sa *SemanticAnalyzer) SetImportManager(im *front.ImportManager) {
	sa.ImportManager = im
	sa.registerImportedFunctions()
}

func (sa *SemanticAnalyzer) SetLibraryMode(isLib bool) {
	sa.IsLibrary = isLib
}

// isNotReady — true, если node — литерал 'notready'.
func isNotReady(node front.Node) bool {
	if node == nil {
		return false
	}
	_, ok := node.(*front.NotReady)
	return ok
}

func (sa *SemanticAnalyzer) registerImportedFunctions() {
	if sa.ImportManager == nil {
		return
	}
	for _, fn := range sa.ImportManager.GetAllFunctions() {
		if !front.IsExportable(fn) {
			continue
		}
		for _, imp := range sa.Program.Imports {
			if !sa.importProvidesFunc(imp, fn) {
				continue
			}
			key := sa.importQualifier(imp) + "." + fn.Name
			if _, exists := sa.ImportedFuncs[key]; !exists {
				sa.ImportedFuncs[key] = fn
			}
			if imp.All {
				if _, exists := sa.ImportedFuncs[fn.Name]; !exists {
					sa.ImportedFuncs[fn.Name] = fn
				}
			}
		}
	}
}

func (sa *SemanticAnalyzer) importQualifier(imp *front.Import) string {
	if imp.Alias != "" {
		return imp.Alias
	}
	return front.GetModuleName(imp.Path)
}

func (sa *SemanticAnalyzer) importProvidesFunc(imp *front.Import, fn *front.Function) bool {
	if imp == nil || fn == nil {
		return false
	}
	if sa.ImportManager != nil && sa.ImportManager.ModuleProvidesFunc(imp.Path, fn) {
		return true
	}
	return fn.File == "<builtin:"+imp.Path+">"
}

func (sa *SemanticAnalyzer) resolveFunction(name string) *front.Function {
	if strings.Contains(name, ".") {
		if fn, ok := sa.ImportedFuncs[name]; ok {
			return fn
		}
	}
	simple := name
	if i := strings.LastIndex(simple, "."); i >= 0 {
		simple = simple[i+1:]
	}
	for _, fn := range sa.Program.Functions {
		if fn.Name == simple {
			return fn
		}
	}
	if fn, ok := sa.ImportedFuncs[simple]; ok {
		return fn
	}
	return nil
}

func (sa *SemanticAnalyzer) Analyze() bool {
	sa.initBuiltinTypes()

	errorDecl := &front.ErrorDecl{
		Name: "Error",
		Fields: []*front.ErrorField{
			{Name: "msg", Type: "string"},
		},
		Parent: "",
	}
	sa.ErrorTypes["Error"] = errorDecl
	sa.GlobalScope.Define("Error", SYM_CONST, "Error", true)

	for _, decl := range sa.Program.ErrorDecls {
		sa.registerErrorDecl(decl)
	}

	sa.registerGlobalVars()

	for _, fn := range sa.Program.Functions {
		sa.registerFunction(fn)
	}

	if !sa.checkMain() {
		return false
	}

	for _, fn := range sa.Program.Functions {
		if sa.isImportedFunction(fn.Name) {
			continue
		}

		sa.CurrentFunction = fn
		sa.CurrentFile = fn.File
		sa.CurrentScope = NewScope(sa.GlobalScope, false)
		sa.analyzeFunction(fn)

		if len(sa.Errors) > 0 {
			return false
		}
	}

	return len(sa.Errors) == 0
}

func (sa *SemanticAnalyzer) registerGlobalVars() {
	for _, g := range sa.Program.GlobalVars {
		if g == nil {
			continue
		}
		if existing := sa.GlobalScope.ResolveLocal(g.Name); existing != nil {
			sa.addError("1500",
				fmt.Sprintf("Global constant '%s' already declared", g.Name),
				g.GetLine(), g.GetColumn(), "")
			continue
		}
		if g.Type == "void" {
			sa.addError("1558",
				fmt.Sprintf("Cannot declare global constant '%s' of type 'void'", g.Name),
				g.GetLine(), g.GetColumn(), "")
			continue
		}

		declType := g.Type
		if g.IsArray {
			elem := g.ElemType
			if elem == "" {
				elem = "any"
			}
			declType = "arr[" + elem + "]"
		}

		if !sa.isValidType(g.Type) &&
			!utils.IsUnionType(g.Type) &&
			!utils.IsArrayType(declType) {
			sa.addError("1506",
				fmt.Sprintf("Unknown type '%s' for global constant '%s'", g.Type, g.Name),
				g.GetLine(), g.GetColumn(), "")
			continue
		}

		if g.Expr == nil {
			sa.addError("1573",
				fmt.Sprintf("Global constant '%s' requires an initializer", g.Name),
				g.GetLine(), g.GetColumn(), "")
			continue
		}

		exprType := sa.getGlobalInitType(g.Expr)
		if exprType == "" {
			sa.addError("1574",
				fmt.Sprintf("Global constant '%s' initializer must be a literal", g.Name),
				g.Expr.GetLine(), g.Expr.GetColumn(), sa.CurrentFile)
			continue
		}
		if exprType == "void" {
			sa.addError("1557",
				fmt.Sprintf("Cannot assign null to global constant '%s'", g.Name),
				g.Expr.GetLine(), g.Expr.GetColumn(), sa.CurrentFile)
			continue
		}
		if !sa.globalInitCompatible(declType, g.Expr) {
			sa.addError("1507",
				fmt.Sprintf("Type mismatch: cannot assign '%s' to global constant '%s' of type '%s'",
					sa.getGlobalInitType(g.Expr), g.Name, declType),
				g.Expr.GetLine(), g.Expr.GetColumn(), sa.CurrentFile)
			continue
		}

		kind := SYM_VARIABLE
		if g.IsConst {
			kind = SYM_CONST
		}
		sym := sa.GlobalScope.Define(g.Name, kind, declType, g.IsExport)
		sym.IsConst = g.IsConst
	}
}

func (sa *SemanticAnalyzer) getGlobalInitType(node front.Node) string {
	switch n := node.(type) {
	case *front.Number:
		if len(n.Value) > 2 && n.Value[0] == '0' {
			prefix := n.Value[1]
			if prefix == 'x' || prefix == 'X' || prefix == 'b' || prefix == 'B' || prefix == 'o' || prefix == 'O' {
				return "int"
			}
		}
		if strings.HasSuffix(n.Value, "f") || strings.HasSuffix(n.Value, "F") {
			return "float"
		}
		if strings.Contains(n.Value, ".") {
			return "double"
		}
		return "int"
	case *front.String:
		return "string"
	case *front.CharLiteral, *front.UnicodeLiteral:
		return "char"
	case *front.NullLiteral:
		return "void"
	case *front.Ident:
		if n.Name == "true" || n.Name == "false" {
			return "bool"
		}
		return ""
	case *front.ArrayLiteral:
		return "arr[any]"
	case *front.DictLiteral:
		return "dict"
	}
	return ""
}

func (sa *SemanticAnalyzer) globalInitCompatible(declType string, expr front.Node) bool {
	exprType := sa.getGlobalInitType(expr)
	if exprType == "" {
		return false
	}
	if declType == exprType {
		return true
	}
	if declType == "any" {
		return exprType != "void"
	}
	if declType == "int" && exprType == "char" {
		return true
	}
	if declType == "char" && exprType == "int" {
		return true
	}

	if utils.IsArrayType(declType) {
		arrLit, ok := expr.(*front.ArrayLiteral)
		if !ok {
			return false
		}
		elemDecl := utils.ParseArrayElemType(declType)
		if elemDecl == "" {
			elemDecl = "any"
		}
		for _, el := range arrLit.Elements {
			if sa.getGlobalInitType(el) == "" {
				return false
			}
			if !sa.globalInitCompatible(elemDecl, el) {
				return false
			}
		}
		return true
	}

	if declType == "dict" {
		dictLit, ok := expr.(*front.DictLiteral)
		if !ok {
			return false
		}
		for _, el := range dictLit.Elements {
			if sa.getGlobalInitType(el.Value) == "" {
				return false
			}
		}
		return true
	}
	return false
}

func (sa *SemanticAnalyzer) isImportedFunction(name string) bool {
	for _, fn := range sa.ImportedFuncs {
		if fn.Name == name {
			return true
		}
	}
	return false
}

func (sa *SemanticAnalyzer) initBuiltinTypes() {
	types := []string{"int", "string", "float", "double", "bool", "char", "arr", "dict", "void", "any"}
	for _, t := range types {
		sa.GlobalScope.Define("type_"+t, SYM_CONST, "type", true)
	}

	builtins := map[string]string{
		"to_int":    "int",
		"to_float":  "float",
		"to_double": "double",
		"to_string": "string",
		"to_bool":   "bool",
		"to_arr":    "arr[any]",
	}
	for name, retType := range builtins {
		sa.GlobalScope.Define(name, SYM_FUNCTION, retType, true)
	}
}

func (sa *SemanticAnalyzer) registerFunction(fn *front.Function) {
	if existing := sa.GlobalScope.Resolve(fn.Name); existing != nil {
		sa.addError("1500", fmt.Sprintf("Function '%s' already declared", fn.Name),
			fn.GetNameLine(), fn.GetNameColumn(), fn.File)
		return
	}
	if _, isError := sa.ErrorTypes[fn.Name]; isError {
		sa.addError("1500",
			fmt.Sprintf("Name '%s' already used as error type", fn.Name),
			fn.GetNameLine(), fn.GetNameColumn(), fn.File)
		return
	}
	sa.GlobalScope.Define(fn.Name, SYM_FUNCTION, fn.ReturnType, fn.IsExport)
}

func (sa *SemanticAnalyzer) checkMain() bool {
	if sa.IsLibrary {
		return true
	}
	if errors.HasFatal() {
		return false
	}
	mainSym := sa.GlobalScope.Resolve("main")
	if mainSym == nil {
		sa.addError("1501", "No main() function found", 0, 0, "")
		return false
	}
	if mainSym.Type != "void" {
		sa.addError("1502", "main() must return void", 0, 0, "")
		return false
	}
	for _, fn := range sa.Program.Functions {
		if fn.Name == "main" {
			if fn.IsAsync {
				sa.addError("1502", "main() cannot be async", fn.GetNameLine(), fn.GetNameColumn(), fn.File)
				return false
			}
			if len(fn.Params) != 1 {
				sa.addError("1503", "main() must take exactly one parameter (arr args)",
					fn.GetNameLine(), fn.GetNameColumn(), fn.File)
				return false
			}
			if !utils.IsArrayType(fn.Params[0].Type) {
				sa.addError("1504", "main() parameter must be of type 'arr'",
					fn.GetNameLine(), fn.GetNameColumn(), fn.File)
				return false
			}
			break
		}
	}
	return true
}

func (sa *SemanticAnalyzer) analyzeFunction(fn *front.Function) {
	sa.LoopDepth = 0

	sa.CurrentScope = NewScope(sa.GlobalScope, false)
	defer func() {
		sa.CurrentScope = sa.CurrentScope.Parent
	}()

	if utils.IsUnionType(fn.ReturnType) {
		for _, t := range utils.ParseUnionTypes(fn.ReturnType) {
			if t == "any" {
				sa.addError("0615",
					fmt.Sprintf("Cannot use 'any' in return union of function '%s'", fn.Name),
					fn.GetLine(), fn.GetColumn(), sa.CurrentFile)
			}
			if utils.IsUnionType(t) {
				sa.addError("0611", "Cannot nest T<...> inside T<...>",
					fn.GetLine(), fn.GetColumn(), sa.CurrentFile)
			}
		}
	}

	// Duplicate params.
	seenParams := make(map[string]bool)
	for _, param := range fn.Params {
		if seenParams[param.Name] {
			sa.addError("1536",
				fmt.Sprintf("Duplicate parameter '%s' in function '%s'", param.Name, fn.Name),
				param.GetLine(), param.GetColumn(), sa.CurrentFile)
		}
		seenParams[param.Name] = true
	}

	for _, param := range fn.Params {
		if utils.IsUnionType(param.Type) {
			for _, t := range utils.ParseUnionTypes(param.Type) {
				if t == "any" {
					sa.addError("0615",
						fmt.Sprintf("Cannot use 'any' in union type of parameter '%s'", param.Name),
						param.GetLine(), param.GetColumn(), sa.CurrentFile)
				}
				if utils.IsUnionType(t) {
					sa.addError("0611", "Cannot nest T<...> inside T<...>",
						param.GetLine(), param.GetColumn(), sa.CurrentFile)
				}
			}
		}
		sa.CurrentScope.Define(param.Name, SYM_VARIABLE, param.Type, false)
	}

	variadicCount := 0
	for i, param := range fn.Params {
		if param.IsVariadic {
			variadicCount++
			if i != len(fn.Params)-1 {
				sa.addError("1576", "Variadic parameter must be the last one",
					param.GetLine(), param.GetColumn(), sa.CurrentFile)
			}
		}
	}
	if variadicCount > 1 {
		sa.addError("1577", "Only one variadic parameter is allowed",
			fn.GetLine(), fn.GetColumn(), sa.CurrentFile)
	}

	// === ASYNC checks ===
	if fn.IsAsync {
		// async char — не поддерживается.
		if fn.ReturnType == "char" {
			sa.addError("0665",
				fmt.Sprintf("'async char' is not allowed — 'char' has no notready state (use 'int' or 'string')"),
				fn.GetNameLine(), fn.GetNameColumn(), sa.CurrentFile)
		}

		// async-функция должна содержать return (для не-void).
		if fn.ReturnType != "void" && fn.Body != nil && !sa.hasReturn(fn.Body) {
			sa.addError("0666",
				fmt.Sprintf("async function '%s' has no 'return' — its value stays 'notready' forever", fn.Name),
				fn.GetNameLine(), fn.GetNameColumn(), sa.CurrentFile)
		}
	}

	if fn.Body != nil {
		sa.analyzeBlock(fn.Body, true)

		if fn.ReturnType != "void" && !sa.hasReturn(fn.Body) {
			sa.addError("1535",
				fmt.Sprintf("Function '%s' must return a value of type '%s'", fn.Name, fn.ReturnType),
				fn.GetNameLine(), fn.GetNameColumn(), sa.CurrentFile)
		}

		if len(fn.Body.Statements) == 0 {
			errors.NewWarning("2003",
				fmt.Sprintf("Empty function body in '%s'", fn.Name),
				fn.GetNameLine(), fn.GetNameColumn(), sa.CurrentFile)
		}

		used := make(map[string]bool)
		sa.collectUsedIdents(fn.Body, used)

		hasIncludeC := sa.containsIncludeC(fn.Body)

		unusedParams := []*front.Param{}
		if fn.Name != "main" {
			for _, param := range fn.Params {
				if !used[param.Name] {
					unusedParams = append(unusedParams, param)
				}
			}
		}

		if len(unusedParams) > 0 {
			if hasIncludeC {
				names := []string{}
				for _, p := range unusedParams {
					names = append(names, "'"+p.Name+"'")
				}
				errors.NewWarningSpan("2004",
					fmt.Sprintf("Could not check if parameters %s in '%s' are used — function contains includeC",
						strings.Join(names, ", "), fn.Name),
					fn.GetNameLine(), fn.GetNameColumn(),
					fn.GetNameLine(), fn.GetNameColumn()+len(fn.Name),
					sa.CurrentFile)
			} else {
				for _, param := range unusedParams {
					errors.NewWarningSpan("2001",
						fmt.Sprintf("Unused parameter '%s' in function '%s'", param.Name, fn.Name),
						param.GetLine(), param.GetColumn(),
						param.GetLine(), param.GetColumn()+len(param.Name),
						sa.CurrentFile)
				}
			}
		}

		sa.checkUnusedVariables(fn.Body, used)
	}
}

func (sa *SemanticAnalyzer) analyzeBlock(block *front.Block, isFunctionBody bool) {
	for _, stmt := range block.Statements {
		sa.analyzeStatement(stmt)
	}
}

// analyzeStatement — statement-level CallExpr: fire-and-forget разрешён для async.
func (sa *SemanticAnalyzer) analyzeStatement(stmt front.Node) {
	if isNotReady(stmt) {
		sa.addError("0598", "Expected statement, got 'notready' literal",
			stmt.GetLine(), stmt.GetColumn(), sa.CurrentFile)
		return
	}
	if call, ok := stmt.(*front.CallExpr); ok {
		if target := sa.resolveFunction(sa.callLookupName(call)); target != nil && target.IsAsync {
			sa.analyzeCallArgs(call.Name, call.Args, target, call.GetLine(), call.GetColumn())
			return
		}
	}
	sa.analyzeNode(stmt)
}

func (sa *SemanticAnalyzer) analyzePostfix(pe *front.PostfixExpr) front.Node {
	sym := sa.CurrentScope.Resolve(pe.VarName)
	if sym == nil {
		sa.addError("1508",
			fmt.Sprintf("Undefined variable '%s'", pe.VarName),
			pe.GetLine(), pe.GetColumn(), sa.CurrentFile)
		return pe
	}
	if sym.Type != "int" {
		sa.addError("1564",
			fmt.Sprintf("'%s' requires an int variable, got '%s'", pe.Op, sym.Type),
			pe.GetLine(), pe.GetColumn(), sa.CurrentFile)
	}
	if sym.IsConst {
		sa.addError("1509",
			fmt.Sprintf("Cannot modify constant '%s'", pe.VarName),
			pe.GetLine(), pe.GetColumn(), sa.CurrentFile)
	}
	return pe
}

func (sa *SemanticAnalyzer) analyzeNode(node front.Node) front.Node {
	switch n := node.(type) {
	case *front.NotReady:
		return n

	case *front.VarDecl:
		return sa.analyzeVarDecl(n)
	case *front.NullLiteral:
		return n
	case *front.PostfixExpr:
		return sa.analyzePostfix(n)
	case *front.UnicodeLiteral:
		return n
	case *front.AwaitExpr:
		return sa.analyzeAwait(n)
	case *front.BreakStmt:
		return sa.analyzeBreak(n)
	case *front.ContinueStmt:
		return sa.analyzeContinue(n)
	case *front.DoWhileStmt:
		return sa.analyzeDoWhile(n)
	case *front.ArrayIndex:
		return sa.analyzeArrayIndex(n)
	case *front.IknowIdoBlock:
		return n
	case *front.Assign:
		return sa.analyzeAssign(n)
	case *front.CharLiteral:
		return sa.analyzeChar(n)
	case *front.BinaryExpr:
		return sa.analyzeBinary(n)
	case *front.ArrayLiteral:
		for _, elem := range n.Elements {
			sa.analyzeNode(elem)
		}
		return n
	case *front.ThrowStmt:
		return sa.analyzeThrow(n)
	case *front.TryStmt:
		return sa.analyzeTry(n)
	case *front.TernaryExpr:
		return sa.analyzeTernary(n)
	case *front.UnaryExpr:
		return sa.analyzeUnary(n)
	case *front.Number:
		return sa.analyzeNumber(n)
	case *front.String:
		return sa.analyzeString(n)
	case *front.Ident:
		return sa.analyzeIdent(n)
	case *front.ReturnStmt:
		return sa.analyzeReturn(n)
	case *front.CallExpr:
		return sa.analyzeCall(n)
	case *front.CallRangeExpr:
		return sa.analyzeCallRange(n)
	case *front.TypeOf:
		return sa.analyzeTypeOf(n)
	case *front.Block:
		sa.analyzeBlock(n, false)
		return n
	case *front.IfStmt:
		return sa.analyzeIf(n)
	case *front.CaseStmt:
		return sa.analyzeCase(n)
	case *front.WhileStmt:
		return sa.analyzeWhile(n)
	case *front.ForInStmt:
		return sa.analyzeForIn(n)
	case *front.FieldAccess:
		return sa.analyzeFieldAccess(n)
	case *front.ErrorInstance:
		return sa.analyzeErrorInstance(n)
	case *front.RangeExpr:
		sa.analyzeNode(n.Start)
		sa.analyzeNode(n.End)
		return n
	case *front.FormatExpr:
		return sa.analyzeFormatExpr(n)
	case *front.IncludeC:
		return n
	default:
		return n
	}
}

func (sa *SemanticAnalyzer) analyzeFieldAccess(fa *front.FieldAccess) front.Node {
	// Проверяем, что Object — alias импорта
	for _, imp := range sa.Program.Imports {
		alias := imp.Alias
		if alias == "" {
			alias = front.GetModuleName(imp.Path)
		}
		if alias == fa.Object {
			// m.PI → ищем PI в глобалах std/math
			if gv := sa.ImportManager.GetGlobalVar(alias, fa.Field); gv != nil {
				return fa // OK
			}
			sa.addError("1547",
				fmt.Sprintf("Module '%s' has no global '%s'", alias, fa.Field),
				fa.GetLine(), fa.GetColumn(), sa.CurrentFile)
			return fa
		}
	}

	sym := sa.CurrentScope.Resolve(fa.Object)
	if sym == nil {
		sa.addError("1514",
			fmt.Sprintf("Undefined identifier '%s'", fa.Object),
			fa.GetLine(), fa.GetColumn(), sa.CurrentFile)
		return fa
	}
	if sym.Type == "dict" {
		return fa
	}
	decl, ok := sa.ErrorTypes[sym.Type]
	if !ok {
		sa.addError("1546",
			fmt.Sprintf("'%s' is not an error type (got '%s')", fa.Object, sym.Type),
			fa.GetLine(), fa.GetColumn(), sa.CurrentFile)
		return fa
	}
	allFields := sa.collectErrorFields(decl)
	if _, exists := allFields[fa.Field]; !exists {
		sa.addError("1547",
			fmt.Sprintf("Error type '%s' has no field '%s'", sym.Type, fa.Field),
			fa.GetLine(), fa.GetColumn(), sa.CurrentFile)
		return fa
	}
	return fa
}

// errorTypeName — простое имя типа ошибки: "net.ConnectionError" → "ConnectionError".
// Типы ошибок живут в глобальном пространстве имён (registerErrorDecl уникален по
// имени, appendUniqueErrors дедуплицирует по Name), поэтому квалификация модулем —
// только синтаксис обращения и не должна попадать в тип символа.
func errorTypeName(qualified string) string {
	if qualified == "" {
		return "Error"
	}
	if idx := strings.LastIndex(qualified, "."); idx >= 0 {
		return qualified[idx+1:]
	}
	return qualified
}

func (sa *SemanticAnalyzer) analyzeTry(try *front.TryStmt) front.Node {
	sa.analyzeBlock(try.Body, false)
	for _, clause := range try.Catches {
		typeName := errorTypeName(clause.TypeName)
		if typeName != "Error" {
			if _, ok := sa.ErrorTypes[typeName]; !ok {
				sa.addError("1560",
					fmt.Sprintf("Unknown error type '%s' in catch", clause.TypeName),
					clause.GetLine(), clause.GetColumn(), sa.CurrentFile)
			}
		}
		if clause.VarName != "" {
			sa.CurrentScope.Define(clause.VarName, SYM_VARIABLE, typeName, false)
		}
		if clause.Body != nil {
			sa.analyzeBlock(clause.Body, false)
		}
	}
	sa.resetUnionCurrentTypes()
	return try
}

func (sa *SemanticAnalyzer) analyzeUnary(unary *front.UnaryExpr) front.Node {
	// notready в любой унарной операции — ошибка.
	if isNotReady(unary.Expr) {
		if unary.Op == "!" {
			sa.addError("1555", "Operator '!' cannot be applied to null",
				unary.GetLine(), unary.GetColumn(), sa.CurrentFile)
		} else if unary.Op == "-" {
			sa.addError("1553", "Cannot use null in arithmetic operation",
				unary.GetLine(), unary.GetColumn(), sa.CurrentFile)
		} else if unary.Op == "$" {
			sa.addError("0633", "'$' cannot be applied to 'void'",
				unary.GetLine(), unary.GetColumn(), sa.CurrentFile)
		}
		return unary
	}

	if unary.Op == "$" {
		sa.analyzeNode(unary.Expr)
		return unary
	}
	if unary.Op == "!" {
		operandType := sa.getNodeType(unary.Expr)
		if operandType == "void" {
			sa.addError("1555", "Operator '!' cannot be applied to null",
				unary.GetLine(), unary.GetColumn(), sa.CurrentFile)
		} else if operandType != "bool" && operandType != "" {
			sa.addError("1526",
				fmt.Sprintf("Operator '!' requires bool, got '%s'", operandType),
				unary.GetLine(), unary.GetColumn(), sa.CurrentFile)
		}
		sa.analyzeNode(unary.Expr)
		return unary
	}
	if unary.Op == "-" {
		operandType := sa.getNodeType(unary.Expr)
		if !sa.isNumericType(operandType) && operandType != "" {
			sa.addError("1527",
				fmt.Sprintf("Unary '-' requires numeric, got '%s'", operandType),
				unary.GetLine(), unary.GetColumn(), sa.CurrentFile)
		}
		sa.analyzeNode(unary.Expr)
		return unary
	}
	return unary
}

func (sa *SemanticAnalyzer) analyzeVarDecl(decl *front.VarDecl) front.Node {
	// === Union T<...> ===
	if utils.IsUnionType(decl.Type) {
		types := utils.ParseUnionTypes(decl.Type)
		for _, t := range types {
			if utils.IsUnionType(t) {
				sa.addError("0611", "Cannot nest T<...> inside T<...>",
					decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
				return decl
			}
			if t == "any" {
				sa.addError("0615",
					"Cannot use 'any' inside T<...>", decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
				return decl
			}
		}

		if decl.Expr != nil {
			exprType := sa.analyzeExpressionAndGetType(decl.Expr)
			if exprType == "void" {
				sa.addError("1557",
					"Cannot assign null to union", decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
				return decl
			}
			if !utils.IsTypeInUnion(decl.Type, exprType) {
				sa.addError("0612",
					fmt.Sprintf("Type '%s' is not in union '%s'", exprType, decl.Type),
					decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
				return decl
			}
			decl.CurrentType = exprType
		}

		sym := sa.CurrentScope.Define(decl.Name, SYM_VARIABLE, decl.Type, false)
		sym.IsConst = decl.IsConst
		return decl
	}

	// === dict ===
	if decl.Type == "dict" {
		sym := sa.CurrentScope.Define(decl.Name, SYM_VARIABLE, decl.Type, false)
		sym.IsConst = decl.IsConst
		if decl.Expr != nil {
			if lit, ok := decl.Expr.(*front.DictLiteral); ok {
				sym.DictKeyTypes = make(map[string]string)
				for _, elem := range lit.Elements {
					keyType := sa.getNodeType(elem.Value)
					if keyType != "" {
						sym.DictKeyTypes[elem.Key] = keyType
					}
					sa.analyzeNode(elem.Value)
				}
			}
		}
		return decl
	}

	// === Массив arr[...] ===
	if decl.IsArray {
		if decl.ElemType == "void" {
			sa.addError("1543",
				"Cannot declare array of type 'void'",
				decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
			return decl
		}

		declElem := decl.ElemType
		if declElem == "" {
			declElem = "any"
		}
		declType := "arr[" + declElem + "]"

		if decl.Expr != nil {
			if arrLit, ok := decl.Expr.(*front.ArrayLiteral); ok {
				expectedElemType := decl.ElemType
				if expectedElemType == "" || expectedElemType == "any" {
					for _, elem := range arrLit.Elements {
						if _, isNull := elem.(*front.NullLiteral); isNull {
							sa.addError("1542",
								"Cannot use null in heterogeneous array",
								elem.GetLine(), elem.GetColumn(), sa.CurrentFile)
							continue
						}
						sa.getNodeType(elem)
					}
				} else {
					for _, elem := range arrLit.Elements {
						if utils.IsArrayType(expectedElemType) {
							if _, ok := elem.(*front.ArrayLiteral); !ok {
								if _, isNull := elem.(*front.NullLiteral); isNull {
									sa.addError("1542",
										fmt.Sprintf("Cannot use null in array of type '%s'", expectedElemType),
										elem.GetLine(), elem.GetColumn(), sa.CurrentFile)
									continue
								}
								sa.addError("1534",
									fmt.Sprintf("Array element type mismatch: expected '%s', got '%s'",
										expectedElemType, sa.getNodeType(elem)),
									elem.GetLine(), elem.GetColumn(), sa.CurrentFile)
							}
						} else {
							elemType := sa.getNodeType(elem)
							if elemType == "void" {
								continue
							}
							if elemType != expectedElemType && elemType != "" {
								sa.addError("1534",
									fmt.Sprintf("Array element type mismatch: expected '%s', got '%s'",
										expectedElemType, elemType),
									elem.GetLine(), elem.GetColumn(), sa.CurrentFile)
							}
						}
					}
				}
				for _, elem := range arrLit.Elements {
					sa.analyzeNode(elem)
				}
			} else {
				exprType := sa.analyzeExpressionAndGetType(decl.Expr)
				if exprType != "" && exprType != "void" && exprType != "any" {
					if !utils.IsArrayType(exprType) || !sa.arrayArgCompatible(declType, exprType) {
						sa.addError("1507",
							fmt.Sprintf("Type mismatch: cannot assign '%s' to '%s'", exprType, declType),
							decl.Expr.GetLine(), decl.Expr.GetColumn(), sa.CurrentFile)
					}
				}
			}
		}

		sym := sa.CurrentScope.Define(decl.Name, SYM_VARIABLE, declType, false)
		sym.IsConst = decl.IsConst
		return decl
	}

	// === Скаляр ===
	if existing := sa.CurrentScope.ResolveLocal(decl.Name); existing != nil {
		sa.addError("1505", fmt.Sprintf("Variable '%s' already declared in this scope", decl.Name),
			decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
		return decl
	}
	if !sa.isValidType(decl.Type) {
		sa.addError("1506", fmt.Sprintf("Unknown type '%s'", decl.Type),
			decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
		return decl
	}

	if decl.Expr != nil {
		exprType := sa.analyzeExpressionAndGetType(decl.Expr)

		if exprType == "void" {
			if decl.Type == "void" {
				sa.addError("1558", "Cannot declare variable of type 'void'",
					decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
				return decl
			}
			if decl.Type == "any" {
				sa.addError("1557",
					"Cannot assign null to 'any'",
					decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
				return decl
			}
			sym := sa.CurrentScope.Define(decl.Name, SYM_VARIABLE, decl.Type, false)
			sym.IsConst = decl.IsConst
			return decl
		}

		if decl.Type != "any" && decl.Type != exprType && exprType != "" {
			sa.addError("1507", fmt.Sprintf("Type mismatch: cannot assign '%s' to '%s'", exprType, decl.Type),
				decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
			return decl
		}
	}

	sym := sa.CurrentScope.Define(decl.Name, SYM_VARIABLE, decl.Type, false)
	sym.IsConst = decl.IsConst
	return decl
}

func (sa *SemanticAnalyzer) analyzeExpressionAndGetType(expr front.Node) string {
	if expr == nil {
		return ""
	}
	sa.analyzeNode(expr) // проходим по всему дереву, собираем ошибки/варнинги
	return sa.getNodeType(expr)
}

func (sa *SemanticAnalyzer) analyzeAssign(assign *front.Assign) front.Node {
	sym := sa.CurrentScope.Resolve(assign.Name)
	if sym == nil {
		sa.addError("1508", fmt.Sprintf("Undefined variable '%s'", assign.Name),
			assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
		return assign
	}

	// === x[i] = ... ===
	if assign.Index != nil {
		if sym.IsConst {
			sa.addError("1509",
				fmt.Sprintf("Cannot modify constant '%s'", assign.Name),
				assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
			return assign
		}
		if !utils.IsArrayType(sym.Type) && sym.Type != "dict" {
			sa.addError("1572",
				fmt.Sprintf("Cannot index non-array variable '%s' (type '%s')",
					assign.Name, sym.Type),
				assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
			return assign
		}

		indexType := sa.getNodeType(assign.Index)
		if indexType != "int" && indexType != "string" && indexType != "" {
			sa.addError("1570",
				fmt.Sprintf("Array index must be int, got '%s'", indexType),
				assign.Index.GetLine(), assign.Index.GetColumn(), sa.CurrentFile)
		}

		if assign.Op != "" && assign.Op != "=" {
			sa.checkCompoundAssignOp(assign, sym.Type, assign.Expr)
		} else {
			valueType := sa.getNodeType(assign.Expr)
			elemType := "any"
			if sym.Type != "dict" {
				elemType = utils.ParseArrayElemType(sym.Type)
				if elemType == "" {
					elemType = "any"
				}
			}
			if valueType != "void" && elemType != "any" && valueType != elemType && valueType != "" {
				sa.addError("1510",
					fmt.Sprintf("Type mismatch: cannot assign '%s' to '%s' element",
						valueType, elemType),
					assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
			}
		}

		sa.analyzeNode(assign.Index)
		sa.analyzeNode(assign.Expr)
		return assign
	}

	// === x.field = ... ===
	if assign.Field != "" {
		// error-поля иммутабельны.
		if _, isErr := sa.ErrorTypes[sym.Type]; isErr {
			sa.addError("1596",
				fmt.Sprintf("Cannot assign to field '%s' of error value '%s' — error instances are immutable",
					assign.Field, assign.Name),
				assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
			return assign
		}
		if sym.IsConst {
			sa.addError("1509",
				fmt.Sprintf("Cannot modify constant '%s'", assign.Name),
				assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
			return assign
		}
		if sym.Type != "dict" {
			sa.addError("1546",
				fmt.Sprintf("Cannot assign to field '%s' of '%s' (type '%s'); only dict supports field assignment",
					assign.Field, assign.Name, sym.Type),
				assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
			return assign
		}
		sa.analyzeNode(assign.Expr)
		return assign
	}

	// === x = ... (простое или compound) ===
	if sym.IsConst {
		sa.addError("1509",
			fmt.Sprintf("Cannot assign to constant '%s'", assign.Name),
			assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
		return assign
	}

	if assign.Expr == nil {
		return assign
	}

	if assign.Op != "" && assign.Op != "=" {
		sa.checkCompoundAssignOp(assign, sym.Type, assign.Expr)
		sa.analyzeNode(assign.Expr)
		return assign
	}

	exprType := sa.analyzeExpressionAndGetType(assign.Expr)

	if utils.IsUnionType(sym.Type) {
		if exprType == "void" {
			sym.CurrentType = ""
			return assign
		}
		if !utils.IsTypeInUnion(sym.Type, exprType) {
			sa.addError("0612",
				fmt.Sprintf("Type '%s' is not in union '%s'", exprType, sym.Type),
				assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
			return assign
		}
		sym.CurrentType = exprType
		return assign
	}

	if exprType == "void" {
		if sym.Type == "any" {
			sa.addError("1557",
				"Cannot assign null to 'any'",
				assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
			return assign
		}
		return assign
	}

	if utils.IsArrayType(sym.Type) && utils.IsArrayType(exprType) {
		if !sa.arrayArgCompatible(sym.Type, exprType) {
			sa.addError("1510",
				fmt.Sprintf("Type mismatch: cannot assign '%s' to '%s' (variable '%s')",
					exprType, sym.Type, assign.Name),
				assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
		}
		return assign
	}

	if sym.Type != "any" && sym.Type != exprType && exprType != "" {
		sa.addError("1510",
			fmt.Sprintf("Type mismatch: cannot assign '%s' to '%s' (variable '%s')",
				exprType, sym.Type, assign.Name),
			assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
		return assign
	}

	return assign
}

func (sa *SemanticAnalyzer) checkCompoundAssignOp(assign *front.Assign, symType string, expr front.Node) {
	exprType := sa.analyzeExpressionAndGetType(expr)
	op := strings.TrimSuffix(assign.Op, "=")

	if symType == "any" {
		return
	}

	if op == "+" && symType == "string" {
		if exprType == "string" || exprType == "char" || exprType == "any" {
			return
		}
		sa.addError("1510",
			fmt.Sprintf("Cannot apply '%s' to string and '%s'", assign.Op, exprType),
			assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
		return
	}
	if op == "+" && symType == "char" {
		if exprType == "string" || exprType == "char" || exprType == "any" {
			return
		}
		sa.addError("1510",
			fmt.Sprintf("Cannot apply '%s' to char and '%s'", assign.Op, exprType),
			assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
		return
	}
	if sa.isNumericType(symType) {
		if op == "%" && symType != "int" {
			sa.addError("1511",
				fmt.Sprintf("'%%=' requires int, got '%s'", symType),
				assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
			return
		}
		if sa.isNumericType(exprType) {
			return
		}
		sa.addError("1510",
			fmt.Sprintf("Cannot apply '%s' to '%s' and '%s'", assign.Op, symType, exprType),
			assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
		return
	}
	sa.addError("1511",
		fmt.Sprintf("Operator '%s' not supported for type '%s'", assign.Op, symType),
		assign.GetLine(), assign.GetColumn(), sa.CurrentFile)
}

func (sa *SemanticAnalyzer) analyzeTypeOf(typeOf *front.TypeOf) front.Node {
	sa.analyzeNode(typeOf.Expr)
	return typeOf
}

func (sa *SemanticAnalyzer) analyzeBinary(bin *front.BinaryExpr) front.Node {
	// notready разрешён только в ==/!=.
	if isNotReady(bin.Left) || isNotReady(bin.Right) {
		if bin.Op != "==" && bin.Op != "!=" {
			sa.addError("0657",
				fmt.Sprintf("'notready' can only be compared with '==' or '!=', not '%s'", bin.Op),
				bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
			return bin
		}
		// ==/!= с notready: ок, не анализируем операнды дальше
		// (сам notready не нужно "анализировать" — он литерал).
		if !isNotReady(bin.Left) {
			sa.analyzeNode(bin.Left)
		}
		if !isNotReady(bin.Right) {
			sa.analyzeNode(bin.Right)
		}
		return bin
	}

	left := sa.analyzeNode(bin.Left)
	right := sa.analyzeNode(bin.Right)

	leftType := sa.getNodeType(left)
	rightType := sa.getNodeType(right)

	if utils.IsUnionType(leftType) || utils.IsUnionType(rightType) {
		return sa.analyzeUnionBinary(bin, leftType, rightType)
	}

	// char: только конкатенация.
	if leftType == "char" || rightType == "char" {
		if bin.Op == "+" &&
			(leftType == "char" || leftType == "string") &&
			(rightType == "char" || rightType == "string") {
			// ок
		} else {
			sa.addError("1571",
				fmt.Sprintf("Operation '%s' is not supported for 'char' type "+
					"(only char + char, char + string, string + char are allowed)", bin.Op),
				bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
			return bin
		}
	}

	if bin.Op == "/" {
		if num, ok := bin.Right.(*front.Number); ok {
			if num.Value == "0" || num.Value == "0.0" {
				errors.NewWarning("1541", "Division by zero",
					bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
			}
		}
	}

	if bin.Op == "+" && leftType == "string" && rightType == "string" {
		return bin
	}

	if leftType == "any" || rightType == "any" {
		return bin
	}

	switch bin.Op {
	case "==", "!=":
		if leftType == "void" || rightType == "void" {
			break // разрешено (сравнение с null)
		}
		if leftType == "dict" && rightType == "dict" {
			break // разрешено
		}
		if utils.IsArrayType(leftType) && utils.IsArrayType(rightType) {
			break // разрешено
		}
		if leftType != rightType && leftType != "" && rightType != "" {
			sa.addError("1512", fmt.Sprintf("Comparison '%s' requires same types (got %s and %s)", bin.Op, leftType, rightType),
				bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
		}
	case "+", "-", "*", "/", "**":
		if leftType == "void" || rightType == "void" {
			sa.addError("1553", "Cannot use null in arithmetic operation",
				bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
			return bin
		}
		if bin.Op == "+" && leftType == "string" && rightType == "string" {
			return bin
		}
		if !sa.isNumericType(leftType) || !sa.isNumericType(rightType) {
			sa.addError("1511", fmt.Sprintf("Arithmetic operation '%s' requires numeric types (got %s and %s)",
				bin.Op, leftType, rightType),
				bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
		}
	case "%":
		if leftType == "void" || rightType == "void" {
			sa.addError("1553", "Cannot use null in arithmetic operation",
				bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
			return bin
		}
		if leftType != "int" || rightType != "int" {
			sa.addError("1511", fmt.Sprintf("Modulo '%%' requires int (got %s and %s)",
				leftType, rightType),
				bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
		}
	case "&&", "||":
		if leftType != "bool" && leftType != "" {
			sa.addError("1528",
				fmt.Sprintf("Operator '%s' requires bool, got '%s'", bin.Op, leftType),
				bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
		}
		if rightType != "bool" && rightType != "" {
			sa.addError("1529",
				fmt.Sprintf("Operator '%s' requires bool, got '%s'", bin.Op, rightType),
				bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
		}
	case "<", ">":
		if !sa.isNumericType(leftType) || !sa.isNumericType(rightType) {
			sa.addError("1512", fmt.Sprintf("Comparison operation '%s' requires numeric types (got %s and %s)",
				bin.Op, leftType, rightType),
				bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
		}
	}
	return bin
}

func (sa *SemanticAnalyzer) analyzeUnionBinary(bin *front.BinaryExpr, leftType, rightType string) front.Node {
	leftCT := sa.getCurrentType(bin.Left)
	rightCT := sa.getCurrentType(bin.Right)

	leftOptions := []string{leftType}
	if utils.IsUnionType(leftType) {
		if leftCT != "" {
			leftOptions = []string{leftCT}
		} else {
			leftOptions = utils.ParseUnionTypes(leftType)
		}
	}
	rightOptions := []string{rightType}
	if utils.IsUnionType(rightType) {
		if rightCT != "" {
			rightOptions = []string{rightCT}
		} else {
			rightOptions = utils.ParseUnionTypes(rightType)
		}
	}

	validCount := 0
	invalidCombos := []string{}
	for _, l := range leftOptions {
		for _, r := range rightOptions {
			if sa.isBinaryOpValid(bin.Op, l, r) {
				validCount++
			} else {
				invalidCombos = append(invalidCombos, l+" "+bin.Op+" "+r)
			}
		}
	}
	totalCombos := len(leftOptions) * len(rightOptions)
	if validCount == 0 {
		sa.addError("0613",
			fmt.Sprintf("Operation '%s' is not valid for any combination in union", bin.Op),
			bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
	} else if validCount < totalCombos {
		sa.addError("0614",
			fmt.Sprintf("Operation '%s' may fail at runtime: not valid for %s",
				bin.Op, strings.Join(invalidCombos, ", ")),
			bin.GetLine(), bin.GetColumn(), sa.CurrentFile)
	}
	return bin
}

func (sa *SemanticAnalyzer) getCurrentType(node front.Node) string {
	if ident, ok := node.(*front.Ident); ok {
		sym := sa.CurrentScope.Resolve(ident.Name)
		if sym != nil && utils.IsUnionType(sym.Type) {
			return sym.CurrentType
		}
	}
	return ""
}

func (sa *SemanticAnalyzer) isBinaryOpValid(op, l, r string) bool {
	switch op {
	case "+":
		if l == "char" && r == "char" {
			return true
		}
		if (l == "string" || r == "string") &&
			(l == "char" || l == "string") &&
			(r == "char" || r == "string") {
			return true
		}
		return sa.isNumericType(l) && sa.isNumericType(r)
	case "-", "*", "/", "**":
		return sa.isNumericType(l) && sa.isNumericType(r)
	case "%":
		return l == "int" && r == "int"
	case "&&", "||":
		return l == "bool" && r == "bool"
	case "<", ">", "<=", ">=", "==", "!=":
		return sa.isNumericType(l) && sa.isNumericType(r)
	}
	return false
}

func (sa *SemanticAnalyzer) analyzeNumber(num *front.Number) front.Node {
	value := num.Value

	// Суффиксы u/w/l — uwee/wee/long
	last := value[len(value)-1]
	if last == 'u' || last == 'U' || last == 'w' || last == 'W' || last == 'l' || last == 'L' {
		trimmed := value[:len(value)-1]
		// Если есть 0x/0b/0o — парсим с базой 0
		if len(trimmed) > 2 && trimmed[0] == '0' {
			prefix := trimmed[1]
			if prefix == 'x' || prefix == 'X' || prefix == 'b' || prefix == 'B' || prefix == 'o' || prefix == 'O' || prefix == 'd' || prefix == 'D' {
				if last == 'u' || last == 'U' {
					_, err := strconv.ParseUint(trimmed, 0, 8)
					if err != nil {
						sa.addError("1513", fmt.Sprintf("Invalid number '%s'", num.Value),
							num.GetLine(), num.GetColumn(), sa.CurrentFile)
					}
					return num
				}
				if last == 'w' || last == 'W' {
					_, err := strconv.ParseInt(trimmed, 0, 8)
					if err != nil {
						sa.addError("1513", fmt.Sprintf("Invalid number '%s'", num.Value),
							num.GetLine(), num.GetColumn(), sa.CurrentFile)
					}
					return num
				}
				// long
				_, err := strconv.ParseInt(trimmed, 0, 64)
				if err != nil {
					sa.addError("1513", fmt.Sprintf("Invalid number '%s'", num.Value),
						num.GetLine(), num.GetColumn(), sa.CurrentFile)
				}
				return num
			}
		}
		// Десятичные
		if last == 'u' || last == 'U' {
			_, err := strconv.ParseUint(trimmed, 10, 8)
			if err != nil {
				sa.addError("1513", fmt.Sprintf("Invalid number '%s'", num.Value),
					num.GetLine(), num.GetColumn(), sa.CurrentFile)
			}
			return num
		}
		if last == 'w' || last == 'W' {
			_, err := strconv.ParseInt(trimmed, 10, 8)
			if err != nil {
				sa.addError("1513", fmt.Sprintf("Invalid number '%s'", num.Value),
					num.GetLine(), num.GetColumn(), sa.CurrentFile)
			}
			return num
		}
		// long
		_, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil {
			sa.addError("1513", fmt.Sprintf("Invalid number '%s'", num.Value),
				num.GetLine(), num.GetColumn(), sa.CurrentFile)
		}
		return num
	}

	// Остальное — как было (float/double/int без суффикса)
	if strings.HasSuffix(value, "f") || strings.HasSuffix(value, "F") {
		value = value[:len(value)-1]
	}
	if len(value) > 2 && value[0] == '0' {
		prefix := value[1]
		if prefix == 'x' || prefix == 'X' || prefix == 'b' || prefix == 'B' || prefix == 'o' || prefix == 'O' {
			_, err := strconv.ParseInt(value, 0, 64)
			if err != nil {
				sa.addError("1513", fmt.Sprintf("Invalid number '%s'", num.Value),
					num.GetLine(), num.GetColumn(), sa.CurrentFile)
			}
			return num
		}
	}
	if _, err := strconv.Atoi(value); err != nil {
		if _, err := strconv.ParseFloat(value, 64); err != nil {
			sa.addError("1513", fmt.Sprintf("Invalid number '%s'", num.Value),
				num.GetLine(), num.GetColumn(), sa.CurrentFile)
		}
	}
	return num
}

func (sa *SemanticAnalyzer) analyzeString(str *front.String) front.Node   { return str }
func (sa *SemanticAnalyzer) analyzeChar(ch *front.CharLiteral) front.Node { return ch }

func (sa *SemanticAnalyzer) analyzeIdent(ident *front.Ident) front.Node {
	if ident.Name == "true" || ident.Name == "false" {
		return ident
	}
	sym := sa.CurrentScope.Resolve(ident.Name)
	if sym == nil {
		sa.addError("1514", fmt.Sprintf("Undefined identifier '%s'", ident.Name),
			ident.GetLine(), ident.GetColumn(), sa.CurrentFile)
	}
	return ident
}

func (sa *SemanticAnalyzer) analyzeReturn(ret *front.ReturnStmt) front.Node {
	if sa.CurrentFunction.ReturnType == "void" {
		if ret.Expr != nil {
			sa.addError("1515", "Cannot return value from void function",
				ret.GetLine(), ret.GetColumn(), sa.CurrentFile)
		}
		return ret
	}

	if utils.IsUnionType(sa.CurrentFunction.ReturnType) {
		if ret.Expr == nil {
			sa.addError("1517",
				fmt.Sprintf("Expected return value of type '%s'", sa.CurrentFunction.ReturnType),
				ret.GetLine(), ret.GetColumn(), sa.CurrentFile)
			return ret
		}
		exprType := sa.analyzeExpressionAndGetType(ret.Expr)
		if exprType == "void" {
			return ret
		}
		if !utils.IsTypeInUnion(sa.CurrentFunction.ReturnType, exprType) {
			sa.addError("0612",
				fmt.Sprintf("Return type '%s' is not in union '%s'",
					exprType, sa.CurrentFunction.ReturnType),
				ret.GetLine(), ret.GetColumn(), sa.CurrentFile)
		}
		return ret
	}

	if ret.Expr != nil {
		exprType := sa.analyzeExpressionAndGetType(ret.Expr)
		if exprType == "void" {
			return ret
		}
		if utils.IsArrayType(sa.CurrentFunction.ReturnType) && utils.IsArrayType(exprType) {
			if !sa.arrayArgCompatible(sa.CurrentFunction.ReturnType, exprType) {
				sa.addError("1516",
					fmt.Sprintf("Return type mismatch: expected '%s', got '%s'",
						sa.CurrentFunction.ReturnType, exprType),
					ret.GetLine(), ret.GetColumn(), sa.CurrentFile)
			}
			return ret
		}
		if sa.CurrentFunction.ReturnType != exprType && exprType != "" {
			sa.addError("1516", fmt.Sprintf("Return type mismatch: expected '%s', got '%s'",
				sa.CurrentFunction.ReturnType, exprType),
				ret.GetLine(), ret.GetColumn(), sa.CurrentFile)
			return ret
		}
	} else {
		sa.addError("1517", fmt.Sprintf("Expected return value of type '%s'", sa.CurrentFunction.ReturnType),
			ret.GetLine(), ret.GetColumn(), sa.CurrentFile)
		return ret
	}
	return ret
}

func isUnderscorePlaceholder(node front.Node) bool {
	if node == nil {
		return false
	}
	id, ok := node.(*front.Ident)
	return ok && id.Name == "_"
}

func (sa *SemanticAnalyzer) checkCallArgType(idx int, arg front.Node, param *front.Param) {
	argType := sa.getNodeType(arg)
	paramType := param.Type

	if utils.IsUnionType(paramType) {
		if argType == "void" {
			sa.addError("1552",
				fmt.Sprintf("Cannot pass null to union parameter %d", idx+1),
				arg.GetLine(), arg.GetColumn(), sa.CurrentFile)
			return
		}
		if !utils.IsTypeInUnion(paramType, argType) && argType != "" {
			sa.addError("0612",
				fmt.Sprintf("Argument %d: type '%s' is not in union '%s'",
					idx+1, argType, paramType),
				arg.GetLine(), arg.GetColumn(), sa.CurrentFile)
		}
		return
	}

	if argType == "void" && paramType == "any" {
		sa.addError("1552",
			fmt.Sprintf("Cannot pass null to 'any' parameter %d", idx+1),
			arg.GetLine(), arg.GetColumn(), sa.CurrentFile)
		return
	}

	if utils.IsArrayType(paramType) && utils.IsArrayType(argType) {
		if !sa.arrayArgCompatible(paramType, argType) {
			sa.addError("1520",
				fmt.Sprintf("Argument %d type mismatch: expected '%s', got '%s'",
					idx+1, paramType, argType),
				arg.GetLine(), arg.GetColumn(), sa.CurrentFile)
		}
		return
	}

	if argType != paramType && argType != "" && paramType != "any" {
		sa.addError("1520",
			fmt.Sprintf("Argument %d type mismatch: expected '%s', got '%s'",
				idx+1, paramType, argType),
			arg.GetLine(), arg.GetColumn(), sa.CurrentFile)
	}
}

func (sa *SemanticAnalyzer) analyzeCallArgs(
	simpleName string,
	args []front.Node,
	targetFunc *front.Function,
	callLine, callCol int,
) bool {
	variadicParamIdx := -1
	for i, p := range targetFunc.Params {
		if p.IsVariadic {
			variadicParamIdx = i
			break
		}
	}
	normalParams := len(targetFunc.Params)
	if variadicParamIdx >= 0 {
		normalParams = variadicParamIdx
	}
	if variadicParamIdx < 0 && len(args) > normalParams {
		sa.addError("1519",
			fmt.Sprintf("Function '%s' expects at most %d arguments, got %d",
				simpleName, normalParams, len(args)),
			callLine, callCol, sa.CurrentFile)
		return false
	}

	for i := 0; i < normalParams; i++ {
		param := targetFunc.Params[i]
		var arg front.Node
		if i < len(args) {
			arg = args[i]
		}

		if isUnderscorePlaceholder(arg) {
			if !param.HasDefault() {
				sa.addError("1538",
					fmt.Sprintf("Argument '_' used for parameter '%s' of function '%s', which has no default value",
						param.Name, simpleName),
					arg.GetLine(), arg.GetColumn(), sa.CurrentFile)
			}
			continue
		}
		if arg == nil {
			if !param.HasDefault() {
				sa.addError("1519",
					fmt.Sprintf("Missing argument for parameter '%s' (position %d) of function '%s'",
						param.Name, i+1, simpleName),
					callLine, callCol, sa.CurrentFile)
			}
			continue
		}
		sa.analyzeNode(arg)
		sa.checkCallArgType(i, arg, param)
	}

	if variadicParamIdx >= 0 {
		for j := normalParams; j < len(args); j++ {
			arg := args[j]
			if isUnderscorePlaceholder(arg) {
				sa.addError("1538",
					fmt.Sprintf("Argument '_' cannot be used for variadic parameter of '%s'", simpleName),
					arg.GetLine(), arg.GetColumn(), sa.CurrentFile)
				continue
			}
			sa.analyzeNode(arg)
		}
	}
	return true
}

func (sa *SemanticAnalyzer) analyzeCall(call *front.CallExpr) front.Node {
	args := call.Args
	isModuleCall := false
	if call.Receiver != "" {
		if sa.CurrentScope.Resolve(call.Receiver) == nil {
			isModuleCall = true
		}
	}
	if !isModuleCall {
		if call.ReceiverNode != nil {
			args = append([]front.Node{call.ReceiverNode}, args...)
		} else if call.Receiver != "" {
			receiverNode := &front.Ident{
				Position: front.Position{Line: call.GetLine(), Column: call.GetColumn()},
				Name:     call.Receiver,
			}
			args = append([]front.Node{receiverNode}, args...)
		}
	}

	simpleName := call.Name
	if strings.Contains(simpleName, ".") {
		simpleName = simpleName[strings.LastIndex(simpleName, ".")+1:]
	}

	builtinFuncs := map[string]bool{
		"to_int":         true,
		"to_float":       true,
		"to_double":      true,
		"to_string":      true,
		"to_bool":        true,
		"to_arr":         true,
		"detruncate":     true,
		"getConfig":      true,
		"getConfigField": true,
	}
	if builtinFuncs[simpleName] {
		for _, arg := range args {
			sa.analyzeNode(arg)
		}
		return call
	}

	sym := sa.CurrentScope.Resolve(simpleName)
	if sym != nil && sym.Kind != SYM_FUNCTION {
		sa.addError("1539",
			fmt.Sprintf("'%s' is not a function", simpleName),
			call.GetLine(), call.GetColumn(), sa.CurrentFile)
		return call
	}

	targetFunc := sa.resolveFunction(sa.callLookupName(call))
	if targetFunc == nil {
		sa.addError("1518", fmt.Sprintf("Undefined function '%s'", simpleName),
			call.GetLine(), call.GetColumn(), sa.CurrentFile)
		return call
	}

	debug.Debug("DEBUG: Found func %p, dep=%v, tip=%q\n", targetFunc, targetFunc.Deprecated, targetFunc.DeprecatedTip)
	debug.Debug("DEBUG: Deprecated=%v File=%s\n", targetFunc.Deprecated, targetFunc.File)
	if targetFunc.Deprecated && sa.isUserFile(targetFunc.File) {
		tip := targetFunc.DeprecatedTip
		if tip == "" {
			tip = "Check the API, if you can. No advice has been assigned yet."
		}
		debug.Debug("Перед Creating warning, tip=%q\n", tip)
		errors.NewWarningWithTip("2006",
			fmt.Sprintf("Function '%s' is deprecated", simpleName),
			call.GetLine(), call.GetColumn(), sa.CurrentFile, tip)
		debug.Debug("После Warning created with tip=%q\n", tip)
	}

	sa.analyzeCallArgs(simpleName, args, targetFunc, call.GetLine(), call.GetColumn())
	return call
}

func (sa *SemanticAnalyzer) isUserFile(filePath string) bool {
	if filePath == "" {
		return false
	}
	if strings.Contains(filePath, "lib:") {
		return false
	}
	if strings.Contains(filePath, "std/") || strings.Contains(filePath, "/std/") {
		return false
	}
	return true
}

func (sa *SemanticAnalyzer) analyzeCallRange(call *front.CallRangeExpr) front.Node {
	sa.analyzeNode(call.Range.Start)
	sa.analyzeNode(call.Range.End)
	for _, arg := range call.Extra {
		sa.analyzeNode(arg)
	}

	startVal := sa.getConstantInt(call.Range.Start)
	endVal := sa.getConstantInt(call.Range.End)
	if startVal < 0 || endVal < 0 {
		sa.addError("1533",
			fmt.Sprintf("Range call '%s' requires constant bounds", call.Name),
			call.GetLine(), call.GetColumn(), sa.CurrentFile)
		return call
	}

	rangeCount := 0
	if startVal <= endVal {
		rangeCount = endVal - startVal + 1
	} else {
		rangeCount = startVal - endVal + 1
	}
	totalArgs := rangeCount + len(call.Extra)

	targetFunc := sa.resolveFunction(call.Name)
	if targetFunc == nil {
		sa.addError("1518", fmt.Sprintf("Undefined function '%s'", call.Name),
			call.GetLine(), call.GetColumn(), sa.CurrentFile)
		return call
	}
	if totalArgs != len(targetFunc.Params) {
		sa.addError("1519", fmt.Sprintf(
			"Function '%s' expects %d arguments, got %d (range %d..%d expands to %d + %d extra)",
			call.Name, len(targetFunc.Params), totalArgs,
			startVal, endVal, rangeCount, len(call.Extra)),
			call.GetLine(), call.GetColumn(), sa.CurrentFile)
		return call
	}
	for i := 0; i < rangeCount; i++ {
		paramType := targetFunc.Params[i].Type
		if paramType != "int" && paramType != "any" {
			sa.addError("1520", fmt.Sprintf(
				"Range argument %d: expected 'int', but function '%s' param is '%s'",
				i+1, call.Name, paramType),
				call.GetLine(), call.GetColumn(), sa.CurrentFile)
			return call
		}
	}
	for i, arg := range call.Extra {
		argType := sa.getNodeType(arg)
		paramType := targetFunc.Params[rangeCount+i].Type
		if argType != paramType && argType != "" && paramType != "any" {
			sa.addError("1520", fmt.Sprintf(
				"Argument %d type mismatch: expected '%s', got '%s'",
				rangeCount+i+1, paramType, argType),
				arg.GetLine(), arg.GetColumn(), sa.CurrentFile)
			return call
		}
	}
	return call
}

func (sa *SemanticAnalyzer) getConstantInt(node front.Node) int {
	switch n := node.(type) {
	case *front.Number:
		if v, err := strconv.Atoi(n.Value); err == nil {
			return v
		}
	case *front.UnaryExpr:
		if n.Op == "-" {
			inner := sa.getConstantInt(n.Expr)
			if inner >= 0 {
				return -inner
			}
		}
	}
	return -1
}

func (sa *SemanticAnalyzer) analyzeIf(ifStmt *front.IfStmt) front.Node {
	condType := sa.getNodeType(ifStmt.Condition)
	if condType != "bool" && condType != "" {
		sa.addError("1521", fmt.Sprintf("If condition must be boolean, got '%s'", condType),
			ifStmt.GetLine(), ifStmt.GetColumn(), sa.CurrentFile)
	}
	if ifStmt.Then != nil {
		sa.analyzeBlock(ifStmt.Then, false)
	}
	for _, elsif := range ifStmt.Elsifs {
		condType = sa.getNodeType(elsif.Condition)
		if condType != "bool" && condType != "" {
			sa.addError("1524", fmt.Sprintf("Elsif condition must be boolean, got '%s'", condType),
				elsif.GetLine(), elsif.GetColumn(), sa.CurrentFile)
		}
		if elsif.Then != nil {
			sa.analyzeBlock(elsif.Then, false)
		}
	}
	if ifStmt.Else != nil {
		sa.analyzeBlock(ifStmt.Else, false)
	}
	sa.resetUnionCurrentTypes()
	return ifStmt
}

func (sa *SemanticAnalyzer) analyzeCase(caseStmt *front.CaseStmt) front.Node {
	valueType := sa.getNodeType(caseStmt.Value)
	seenPatterns := make(map[string]bool)
	for _, branch := range caseStmt.Branches {
		for _, pat := range branch.Patterns {
			patternType := sa.getNodeType(pat)
			if patternType != valueType && patternType != "" {
				sa.addError("1525",
					fmt.Sprintf("Pattern type mismatch: expected '%s', got '%s'",
						valueType, patternType),
					pat.GetLine(), pat.GetColumn(), sa.CurrentFile)
			}
			patKey := sa.getConstantValue(pat)
			if patKey != "" {
				if seenPatterns[patKey] {
					sa.addError("1540", fmt.Sprintf("Duplicate case pattern '%s'", patKey),
						pat.GetLine(), pat.GetColumn(), sa.CurrentFile)
				}
				seenPatterns[patKey] = true
			}
		}
		if branch.Body != nil {
			sa.analyzeBlock(branch.Body, false)
		}
	}
	if caseStmt.Default != nil {
		sa.analyzeBlock(caseStmt.Default, false)
	}
	sa.resetUnionCurrentTypes()
	return caseStmt
}

func (sa *SemanticAnalyzer) getConstantValue(node front.Node) string {
	switch n := node.(type) {
	case *front.Number:
		return n.Value
	case *front.String:
		return n.Value
	}
	return ""
}

func (sa *SemanticAnalyzer) analyzeWhile(while *front.WhileStmt) front.Node {
	sa.LoopDepth++
	defer func() { sa.LoopDepth-- }()
	if while.Condition != nil {
		condType := sa.getNodeType(while.Condition)
		if condType != "bool" && condType != "" {
			sa.addError("1522", fmt.Sprintf("While condition must be boolean, got '%s'", condType),
				while.GetLine(), while.GetColumn(), sa.CurrentFile)
		}
	}
	if while.Body != nil {
		sa.analyzeBlock(while.Body, false)
	}
	sa.resetUnionCurrentTypes()
	return while
}

func (sa *SemanticAnalyzer) analyzeForIn(forIn *front.ForInStmt) front.Node {
	sa.LoopDepth++
	defer func() { sa.LoopDepth-- }()
	iterType := sa.getNodeType(forIn.Iterable)

	var elemType string
	switch {
	case iterType == "string":
		elemType = "string"
	case utils.IsArrayType(iterType):
		elemType = utils.ParseArrayElemType(iterType)
		if elemType == "" {
			elemType = "any"
		}
	default:
		sa.addError("0631",
			fmt.Sprintf("Cannot iterate over '%s' — expected arr or string", iterType),
			forIn.GetLine(), forIn.GetColumn(), sa.CurrentFile)
		return forIn
	}
	if forIn.VarType != elemType && forIn.VarType != "any" && elemType != "any" {
		sa.addError("0632",
			fmt.Sprintf("Element type mismatch: expected '%s', got '%s'",
				elemType, forIn.VarType),
			forIn.GetLine(), forIn.GetColumn(), sa.CurrentFile)
	}
	sa.CurrentScope.Define(forIn.VarName, SYM_VARIABLE, forIn.VarType, false)
	if forIn.Body != nil {
		sa.analyzeBlock(forIn.Body, false)
	}
	sa.resetUnionCurrentTypes()
	return forIn
}

func (sa *SemanticAnalyzer) isValidType(typ string) bool {
	if utils.IsUnionType(typ) {
		for _, t := range utils.ParseUnionTypes(typ) {
			if !sa.isValidType(t) {
				return false
			}
			if utils.IsUnionType(t) {
				return false
			}
			if t == "any" {
				return false
			}
		}
		return true
	}
	validTypes := map[string]bool{
		"int": true, "uwee": true, "wee": true, "long": true,
		"string": true, "float": true, "double": true,
		"bool": true, "char": true, "arr": true, "dict": true,
		"void": true, "any": true,
	}
	return validTypes[typ]
}

func (sa *SemanticAnalyzer) isNumericType(typ string) bool {
	numericTypes := map[string]bool{
		"int": true, "float": true, "double": true, "uwee": true, "wee": true, "long": true,
	}
	return numericTypes[typ]
}

func (sa *SemanticAnalyzer) getNodeType(node front.Node) string {
	switch n := node.(type) {
	case *front.NotReady:
		return "void"
	case *front.Number:
		// Префиксы 0x, 0b, 0o — int
		if len(n.Value) > 2 && n.Value[0] == '0' {
			prefix := n.Value[1]
			if prefix == 'x' || prefix == 'X' || prefix == 'b' || prefix == 'B' || prefix == 'o' || prefix == 'O' {
				// Но суффикс u/w/l может быть!
				last := n.Value[len(n.Value)-1]
				if last == 'u' || last == 'U' {
					return "uwee"
				}
				if last == 'w' || last == 'W' {
					return "wee"
				}
				if last == 'l' || last == 'L' {
					return "long"
				}
				return "int"
			}
		}
		// Суффиксы u/w/l
		last := n.Value[len(n.Value)-1]
		if last == 'u' || last == 'U' {
			return "uwee"
		}
		if last == 'w' || last == 'W' {
			return "wee"
		}
		if last == 'l' || last == 'L' {
			return "long"
		}
		if strings.HasSuffix(n.Value, "f") || strings.HasSuffix(n.Value, "F") {
			return "float"
		}
		if strings.Contains(n.Value, ".") {
			return "double"
		}
		return "int"
	case *front.String:
		return "string"
	case *front.AwaitExpr:
		if sa.CurrentFunction == nil {
			return ""
		}
		switch e := n.Expr.(type) {
		case *front.CallExpr:
			simpleName := e.Name
			if strings.Contains(simpleName, ".") {
				simpleName = simpleName[strings.LastIndex(simpleName, ".")+1:]
			}
			if fn := sa.resolveFunction(simpleName); fn != nil {
				return fn.ReturnType
			}
		case *front.Ident:
			sym := sa.CurrentScope.Resolve(e.Name)
			if sym != nil {
				return sym.Type
			}
		}
		return ""
	case *front.PostfixExpr:
		return "int"
	case *front.ArrayIndex:
		sym := sa.CurrentScope.Resolve(n.Name)
		if sym == nil {
			return ""
		}
		if sym.Type == "dict" {
			return "any"
		}
		if utils.IsArrayType(sym.Type) {
			if len(sym.ArrayElemTypes) > 0 {
				if num, ok := n.Index.(*front.Number); ok {
					if i, err := strconv.Atoi(num.Value); err == nil {
						if i >= 0 && i < len(sym.ArrayElemTypes) {
							return sym.ArrayElemTypes[i]
						}
					}
				}
			}
			elemType := utils.ParseArrayElemType(sym.Type)
			if elemType == "" {
				elemType = "any"
			}
			return elemType
		}
		return ""
	case *front.UnicodeLiteral:
		return "char"
	case *front.CharLiteral:
		return "char"
	case *front.NullLiteral:
		return "void"
	case *front.DictLiteral:
		return "dict"
	case *front.ArrayLiteral:
		return "arr[any]"
	case *front.TypeOf:
		return "string"
	case *front.ErrorInstance:
		return n.TypeName
	case *front.Ident:
		if n.Name == "true" || n.Name == "false" {
			return "bool"
		}
		sym := sa.CurrentScope.Resolve(n.Name)
		if sym != nil {
			return sym.Type
		}
		return ""
	case *front.FieldAccess:
		sym := sa.CurrentScope.Resolve(n.Object)
		if sym == nil {
			return ""
		}
		if sym.Type == "dict" {
			if sym.DictKeyTypes != nil {
				if t, ok := sym.DictKeyTypes[n.Field]; ok {
					return t
				}
			}
			return "any"
		}
		decl, ok := sa.ErrorTypes[sym.Type]
		if !ok {
			return ""
		}
		allFields := sa.collectErrorFields(decl)
		if field, exists := allFields[n.Field]; exists {
			return field.Type
		}
		return ""
	case *front.BinaryExpr:
		leftType := sa.getNodeType(n.Left)
		rightType := sa.getNodeType(n.Right)

		if n.Op == "&&" || n.Op == "||" {
			return "bool"
		}

		// uwee / wee / long
		if leftType == "uwee" || leftType == "wee" || leftType == "long" ||
			rightType == "uwee" || rightType == "wee" || rightType == "long" {
			if leftType == rightType {
				return leftType
			}
			// Разные типы
			if leftType == "long" || rightType == "long" {
				return "long"
			}
			// uwee + wee → int
			return "int"
		}

		if n.Op == "<" || n.Op == ">" || n.Op == "==" || n.Op == "!=" || n.Op == "<=" || n.Op == ">=" {
			return "bool"
		}
		if leftType == "any" || rightType == "any" {
			return "any"
		}
		if n.Op == "+" && leftType == "string" && rightType == "string" {
			return "string"
		}
		if n.Op == "+" && leftType == "char" && rightType == "char" {
			return "string"
		}
		if n.Op == "+" && ((leftType == "char" && rightType == "string") || (leftType == "string" && rightType == "char")) {
			return "string"
		}
		isLeftNumeric := leftType == "int" || leftType == "float" || leftType == "double" || leftType == "char"
		isRightNumeric := rightType == "int" || rightType == "float" || rightType == "double" || rightType == "char"
		if isLeftNumeric && isRightNumeric {
			if leftType == "double" || rightType == "double" {
				return "double"
			}
			if leftType == "float" || rightType == "float" {
				return "float"
			}
			return "int"
		}
		return "int"
	case *front.TernaryExpr:
		thenType := sa.getNodeType(n.Then)
		elseType := sa.getNodeType(n.Else)
		if thenType == elseType {
			return thenType
		}
		if thenType == "any" || elseType == "any" {
			return "any"
		}
		return thenType
	case *front.CallExpr:
		simpleName := n.Name
		if strings.Contains(simpleName, ".") {
			simpleName = simpleName[strings.LastIndex(simpleName, ".")+1:]
		}
		switch simpleName {
		case "to_int":
			return "int"
		case "to_float":
			return "float"
		case "to_double":
			return "double"
		case "to_string":
			return "string"
		case "to_bool":
			return "bool"
		case "to_arr":
			return "arr[any]"
		case "detruncate":
			return "string"
		case "getConfig":
			return "dict"
		case "getConfigField":
			return "any"
		}
		if fn := sa.resolveFunction(sa.callLookupName(n)); fn != nil {
			return fn.ReturnType
		}
		return ""
	case *front.FormatExpr:
		if n.Mode == "Nf" && n.N == 0 {
			return "int"
		}
		return sa.getNodeType(n.Expr)
	case *front.UnaryExpr:
		if n.Op == "$" {
			return "string"
		}
		return sa.getNodeType(n.Expr)
	case *front.RangeExpr:
		return "arr[int]"
	case *front.CallRangeExpr:
		for _, fn := range sa.Program.Functions {
			if fn.Name == n.Name {
				return fn.ReturnType
			}
		}
		if fn, ok := sa.ImportedFuncs[n.Name]; ok {
			return fn.ReturnType
		}
		return ""
	case *front.VarDecl:
		return n.Type
	case *front.Assign:
		sym := sa.CurrentScope.Resolve(n.Name)
		if sym != nil {
			return sym.Type
		}
		return ""
	default:
		return ""
	}
}

// callLookupName — полное имя для резолва: "ar.slice" для модульного вызова,
// иначе простое имя. Receiver-переменная (obj.method) модулем не считается.
func (sa *SemanticAnalyzer) callLookupName(call *front.CallExpr) string {
	if strings.Contains(call.Name, ".") {
		return call.Name
	}
	if call.Receiver != "" && sa.CurrentScope.Resolve(call.Receiver) == nil {
		return call.Receiver + "." + call.Name
	}
	return call.Name
}

func (sa *SemanticAnalyzer) addError(code, message string, line, col int, file string) {
	if code == "" {
		code = "0000"
	}
	if file == "" {
		file = sa.CurrentFile
	}
	sa.Errors = append(sa.Errors, errors.SkorpionError{
		Code: code, Message: message, Line: line, Column: col, File: file,
	})
	errors.NewError(code, message, line, col, file)
}

func (sa *SemanticAnalyzer) analyzeTernary(t *front.TernaryExpr) front.Node {
	condType := sa.getNodeType(t.Condition)
	if condType != "bool" && condType != "" {
		sa.addError("1530",
			fmt.Sprintf("Ternary condition must be bool, got '%s'", condType),
			t.GetLine(), t.GetColumn(), sa.CurrentFile)
	}
	sa.analyzeNode(t.Condition)

	thenType := sa.getNodeType(t.Then)
	elseType := sa.getNodeType(t.Else)
	if thenType != elseType && thenType != "" && elseType != "" {
		sa.addError("1531",
			fmt.Sprintf("Ternary branches type mismatch: '%s' vs '%s'", thenType, elseType),
			t.GetLine(), t.GetColumn(), sa.CurrentFile)
	}
	sa.analyzeNode(t.Then)
	sa.analyzeNode(t.Else)
	return t
}

// ============================================================================
// Helpers
// ============================================================================

func (sa *SemanticAnalyzer) hasReturn(block *front.Block) bool {
	if block == nil {
		return false
	}
	for _, stmt := range block.Statements {
		if sa.nodeHasReturn(stmt) {
			return true
		}
	}
	return false
}

func (sa *SemanticAnalyzer) nodeHasReturn(node front.Node) bool {
	switch n := node.(type) {
	case *front.ReturnStmt:
		return true
	case *front.DoWhileStmt:
		return false
	case *front.Block:
		return sa.hasReturn(n)
	case *front.TryStmt:
		if n.Body != nil && sa.hasReturn(n.Body) {
			return true
		}
		allCatchesReturn := true
		for _, clause := range n.Catches {
			if clause.Body == nil || !sa.hasReturn(clause.Body) {
				allCatchesReturn = false
				break
			}
		}
		if len(n.Catches) > 0 && allCatchesReturn {
			return true
		}
		return false
	case *front.IfStmt:
		if sa.hasReturn(n.Then) {
			return true
		}
		allElsifsReturn := true
		for _, elsif := range n.Elsifs {
			if !sa.hasReturn(elsif.Then) {
				allElsifsReturn = false
				break
			}
		}
		if n.Else != nil && sa.hasReturn(n.Else) && allElsifsReturn {
			return true
		}
		return false
	case *front.CaseStmt:
		if n.Default != nil && sa.hasReturn(n.Default) {
			for _, branch := range n.Branches {
				if !sa.hasReturn(branch.Body) {
					return false
				}
			}
			return true
		}
		return false
	case *front.WhileStmt:
		return false
	case *front.ForInStmt:
		return false
	}
	return false
}

func (sa *SemanticAnalyzer) collectUsedIdents(node front.Node, used map[string]bool) {
	if node == nil {
		return
	}
	switch n := node.(type) {
	case *front.NotReady:
		// литерал, ничего
	case *front.Block:
		for _, stmt := range n.Statements {
			if stmt != nil {
				sa.collectUsedIdents(stmt, used)
			}
		}
	case *front.PostfixExpr:
		used[n.VarName] = true
	case *front.AwaitExpr:
		if n.Expr != nil {
			sa.collectUsedIdents(n.Expr, used)
		}
	case *front.RangeExpr:
		if n.Start != nil {
			sa.collectUsedIdents(n.Start, used)
		}
		if n.End != nil {
			sa.collectUsedIdents(n.End, used)
		}
	case *front.BreakStmt:
	case *front.ContinueStmt:
	case *front.DoWhileStmt:
		if n.Body != nil {
			sa.collectUsedIdents(n.Body, used)
		}
		if n.Condition != nil {
			sa.collectUsedIdents(n.Condition, used)
		}
	case *front.IncludeC:
	case *front.VarDecl:
		if n.Expr != nil {
			sa.collectUsedIdents(n.Expr, used)
		}
	case *front.Assign:
		used[n.Name] = true
		if n.Expr != nil {
			sa.collectUsedIdents(n.Expr, used)
		}
	case *front.DeferStmt:
		if n.CallExpr != nil {
			for _, arg := range n.CallExpr.Args {
				if arg != nil {
					sa.collectUsedIdents(arg, used)
				}
			}
		}
	case *front.Ident:
		used[n.Name] = true
	case *front.BinaryExpr:
		if n.Left != nil {
			sa.collectUsedIdents(n.Left, used)
		}
		if n.Right != nil {
			sa.collectUsedIdents(n.Right, used)
		}
	case *front.UnaryExpr:
		if n.Expr != nil {
			sa.collectUsedIdents(n.Expr, used)
		}
	case *front.CallExpr:
		for _, arg := range n.Args {
			if arg != nil {
				sa.collectUsedIdents(arg, used)
			}
		}
	case *front.CallRangeExpr:
		if n.Range != nil {
			if n.Range.Start != nil {
				sa.collectUsedIdents(n.Range.Start, used)
			}
			if n.Range.End != nil {
				sa.collectUsedIdents(n.Range.End, used)
			}
		}
		for _, arg := range n.Extra {
			if arg != nil {
				sa.collectUsedIdents(arg, used)
			}
		}
	case *front.ReturnStmt:
		if n.Expr != nil {
			sa.collectUsedIdents(n.Expr, used)
		}
	case *front.FormatExpr:
		if n.Expr != nil {
			sa.collectUsedIdents(n.Expr, used)
		}
	case *front.IfStmt:
		if n.Condition != nil {
			sa.collectUsedIdents(n.Condition, used)
		}
		if n.Then != nil {
			sa.collectUsedIdents(n.Then, used)
		}
		for _, elsif := range n.Elsifs {
			if elsif.Condition != nil {
				sa.collectUsedIdents(elsif.Condition, used)
			}
			if elsif.Then != nil {
				sa.collectUsedIdents(elsif.Then, used)
			}
		}
		if n.Else != nil {
			sa.collectUsedIdents(n.Else, used)
		}
	case *front.WhileStmt:
		if n.Condition != nil {
			sa.collectUsedIdents(n.Condition, used)
		}
		if n.Body != nil {
			sa.collectUsedIdents(n.Body, used)
		}
	case *front.ForInStmt:
		if n.Iterable != nil {
			sa.collectUsedIdents(n.Iterable, used)
		}
		if n.Body != nil {
			sa.collectUsedIdents(n.Body, used)
		}
	case *front.TryStmt:
		if n.Body != nil {
			sa.collectUsedIdents(n.Body, used)
		}
		for _, clause := range n.Catches {
			if clause.VarName != "" {
				used[clause.VarName] = true
			}
			if clause.Body != nil {
				sa.collectUsedIdents(clause.Body, used)
			}
		}
	case *front.CaseStmt:
		if n.Value != nil {
			sa.collectUsedIdents(n.Value, used)
		}
		for _, branch := range n.Branches {
			for _, pat := range branch.Patterns {
				sa.collectUsedIdents(pat, used)
			}
			if branch.Body != nil {
				sa.collectUsedIdents(branch.Body, used)
			}
		}
		if n.Default != nil {
			sa.collectUsedIdents(n.Default, used)
		}
	case *front.TypeOf:
		if n.Expr != nil {
			sa.collectUsedIdents(n.Expr, used)
		}
	case *front.ArrayLiteral:
		for _, elem := range n.Elements {
			if elem != nil {
				sa.collectUsedIdents(elem, used)
			}
		}
	case *front.ArrayIndex:
		used[n.Name] = true
		if n.Index != nil {
			sa.collectUsedIdents(n.Index, used)
		}
	case *front.ArrayLength:
		used[n.Name] = true
	case *front.ArrayAdd:
		used[n.Name] = true
		if n.Elem != nil {
			sa.collectUsedIdents(n.Elem, used)
		}
	case *front.TernaryExpr:
		if n.Condition != nil {
			sa.collectUsedIdents(n.Condition, used)
		}
		if n.Then != nil {
			sa.collectUsedIdents(n.Then, used)
		}
		if n.Else != nil {
			sa.collectUsedIdents(n.Else, used)
		}
	case *front.ThrowStmt:
		if n.Expr != nil {
			sa.collectUsedIdents(n.Expr, used)
		}
	case *front.ErrorInstance:
		if n.Fields != nil {
			for _, value := range n.Fields {
				if value != nil {
					sa.collectUsedIdents(value, used)
				}
			}
		}
	case *front.FieldAccess:
		used[n.Object] = true
	}
}

func (sa *SemanticAnalyzer) checkUnusedVariables(block *front.Block, used map[string]bool) {
	if block == nil {
		return
	}
	for _, stmt := range block.Statements {
		switch n := stmt.(type) {
		case *front.VarDecl:
			if !used[n.Name] {
				errors.NewWarning("2000",
					fmt.Sprintf("Unused variable '%s'", n.Name),
					n.GetLine(), n.GetColumn(), sa.CurrentFile)
			}
		case *front.IfStmt:
			sa.checkUnusedVariables(n.Then, used)
			for _, elsif := range n.Elsifs {
				sa.checkUnusedVariables(elsif.Then, used)
			}
			if n.Else != nil {
				sa.checkUnusedVariables(n.Else, used)
			}
		case *front.WhileStmt:
			sa.checkUnusedVariables(n.Body, used)
		case *front.ForInStmt:
			sa.checkUnusedVariables(n.Body, used)
		case *front.Block:
			sa.checkUnusedVariables(n, used)
		case *front.CaseStmt:
			for _, branch := range n.Branches {
				sa.checkUnusedVariables(branch.Body, used)
			}
			if n.Default != nil {
				sa.checkUnusedVariables(n.Default, used)
			}
		}
	}
}

func (sa *SemanticAnalyzer) registerErrorDecl(decl *front.ErrorDecl) {
	if _, exists := sa.ErrorTypes[decl.Name]; exists {
		sa.addError("1500",
			fmt.Sprintf("Error type '%s' already declared", decl.Name),
			decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
		return
	}
	parent, ok := sa.ErrorTypes[decl.Parent]
	if !ok {
		sa.addError("1549",
			fmt.Sprintf("Unknown parent error type '%s'", decl.Parent),
			decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
		return
	}
	parentFields := make(map[string]*front.ErrorField)
	for _, f := range parent.Fields {
		parentFields[f.Name] = f
	}
	for _, field := range decl.Fields {
		if parentField, ok := parentFields[field.Name]; ok {
			if parentField.Type != field.Type {
				sa.addError("1550",
					fmt.Sprintf("Field '%s' type mismatch with parent '%s': expected '%s', got '%s'",
						field.Name, decl.Parent, parentField.Type, field.Type),
					field.GetLine(), field.GetColumn(), sa.CurrentFile)
			}
		}
	}
	for _, field := range decl.Fields {
		if !sa.isValidType(field.Type) {
			sa.addError("1506",
				fmt.Sprintf("Unknown field type '%s'", field.Type),
				field.GetLine(), field.GetColumn(), sa.CurrentFile)
		}
	}
	sa.ErrorTypes[decl.Name] = decl
	sa.GlobalScope.Define(decl.Name, SYM_CONST, decl.Name, true)
}

func (sa *SemanticAnalyzer) analyzeErrorInstance(inst *front.ErrorInstance) front.Node {
	decl, ok := sa.ErrorTypes[inst.TypeName]
	if !ok {
		sa.addError("1560",
			fmt.Sprintf("Unknown error type '%s'", inst.TypeName),
			inst.GetLine(), inst.GetColumn(), sa.CurrentFile)
		return inst
	}
	allFields := sa.collectErrorFields(decl)

	for fieldName, value := range inst.Fields {
		field, exists := allFields[fieldName]
		if !exists {
			sa.addError("1547",
				fmt.Sprintf("Error type '%s' has no field '%s'", inst.TypeName, fieldName),
				value.GetLine(), value.GetColumn(), sa.CurrentFile)
			continue
		}
		valueType := sa.getNodeType(value)
		if valueType != field.Type && valueType != "" {
			sa.addError("1532",
				fmt.Sprintf("Field '%s' type mismatch: expected '%s', got '%s'",
					fieldName, field.Type, valueType),
				value.GetLine(), value.GetColumn(), sa.CurrentFile)
		}
		sa.analyzeNode(value)
	}

	for fieldName, field := range allFields {
		if _, passed := inst.Fields[fieldName]; !passed {
			if field.DefaultValue == nil {
				sa.addError("1551",
					fmt.Sprintf("Missing required field '%s' in error '%s'",
						fieldName, inst.TypeName),
					inst.GetLine(), inst.GetColumn(), sa.CurrentFile)
			}
		}
	}
	return inst
}

func (sa *SemanticAnalyzer) collectErrorFields(decl *front.ErrorDecl) map[string]*front.ErrorField {
	fields := make(map[string]*front.ErrorField)
	if decl.Parent != "" {
		if parent, ok := sa.ErrorTypes[decl.Parent]; ok {
			parentFields := sa.collectErrorFields(parent)
			for name, field := range parentFields {
				fields[name] = field
			}
		}
	}
	for _, field := range decl.Fields {
		fields[field.Name] = field
	}
	return fields
}

func (sa *SemanticAnalyzer) analyzeThrow(throw *front.ThrowStmt) front.Node {
	if throw.Expr == nil {
		sa.addError("0000", "throw requires an expression",
			throw.GetLine(), throw.GetColumn(), sa.CurrentFile)
		return throw
	}
	exprType := sa.analyzeExpressionAndGetType(throw.Expr)
	if _, ok := sa.ErrorTypes[exprType]; !ok {
		sa.addError("1548",
			fmt.Sprintf("Cannot throw non-error type '%s'", exprType),
			throw.GetLine(), throw.GetColumn(), sa.CurrentFile)
		return throw
	}
	sa.analyzeNode(throw.Expr)
	return throw
}

func (sa *SemanticAnalyzer) containsIncludeC(node front.Node) bool {
	if node == nil {
		return false
	}
	switch n := node.(type) {
	case *front.IncludeC:
		return true
	case *front.Block:
		for _, stmt := range n.Statements {
			if sa.containsIncludeC(stmt) {
				return true
			}
		}
	case *front.IfStmt:
		if n.Then != nil && sa.containsIncludeC(n.Then) {
			return true
		}
		for _, elsif := range n.Elsifs {
			if elsif.Then != nil && sa.containsIncludeC(elsif.Then) {
				return true
			}
		}
		if n.Else != nil && sa.containsIncludeC(n.Else) {
			return true
		}
	case *front.WhileStmt:
		return sa.containsIncludeC(n.Body)
	case *front.ForInStmt:
		if n.Body != nil {
			return sa.containsIncludeC(n.Body)
		}
		return false
	case *front.TryStmt:
		if n.Body != nil && sa.containsIncludeC(n.Body) {
			return true
		}
		for _, clause := range n.Catches {
			if clause.Body != nil && sa.containsIncludeC(clause.Body) {
				return true
			}
		}
	case *front.CaseStmt:
		for _, branch := range n.Branches {
			if branch.Body != nil && sa.containsIncludeC(branch.Body) {
				return true
			}
		}
		if n.Default != nil && sa.containsIncludeC(n.Default) {
			return true
		}
	}
	return false
}

func (sa *SemanticAnalyzer) resetUnionCurrentTypes() {
	for s := sa.CurrentScope; s != nil; s = s.Parent {
		for _, sym := range s.Symbols {
			if utils.IsUnionType(sym.Type) {
				sym.CurrentType = ""
			}
		}
	}
}

func (sa *SemanticAnalyzer) analyzeFormatExpr(fe *front.FormatExpr) front.Node {
	sa.analyzeNode(fe.Expr)
	exprType := sa.analyzeExpressionAndGetType(fe.Expr)
	if !sa.isNumericType(exprType) && exprType != "" {
		sa.addError("0626",
			fmt.Sprintf("Format operator '^' can only be applied to numeric types, got '%s'", exprType),
			fe.GetLine(), fe.GetColumn(), sa.CurrentFile)
		return fe
	}
	return fe
}

func (sa *SemanticAnalyzer) analyzeArrayIndex(idx *front.ArrayIndex) front.Node {
	sym := sa.CurrentScope.Resolve(idx.Name)
	if sym == nil {
		sa.addError("1514",
			fmt.Sprintf("Undefined identifier '%s'", idx.Name),
			idx.GetLine(), idx.GetColumn(), sa.CurrentFile)
		return idx
	}
	if sym.Type == "dict" {
		sa.analyzeNode(idx.Index)
		return idx
	}
	if !utils.IsArrayType(sym.Type) {
		sa.addError("1572",
			fmt.Sprintf("Cannot index non-array variable '%s' (type '%s')",
				idx.Name, sym.Type),
			idx.GetLine(), idx.GetColumn(), sa.CurrentFile)
		return idx
	}
	indexType := sa.getNodeType(idx.Index)
	if indexType != "int" && indexType != "" {
		sa.addError("1570",
			fmt.Sprintf("Array index must be int, got '%s'", indexType),
			idx.Index.GetLine(), idx.Index.GetColumn(), sa.CurrentFile)
	}
	sa.analyzeNode(idx.Index)
	return idx
}

func (sa *SemanticAnalyzer) analyzeBreak(br *front.BreakStmt) front.Node {
	if sa.LoopDepth == 0 {
		sa.addError("1561", "'break' outside of a loop",
			br.GetLine(), br.GetColumn(), sa.CurrentFile)
	}
	return br
}

func (sa *SemanticAnalyzer) analyzeContinue(cont *front.ContinueStmt) front.Node {
	if sa.LoopDepth == 0 {
		sa.addError("1562", "'continue' outside of a loop",
			cont.GetLine(), cont.GetColumn(), sa.CurrentFile)
	}
	return cont
}

func (sa *SemanticAnalyzer) analyzeDoWhile(dw *front.DoWhileStmt) front.Node {
	sa.LoopDepth++
	defer func() { sa.LoopDepth-- }()
	if dw.Body != nil {
		sa.analyzeBlock(dw.Body, false)
	}
	if dw.Condition != nil {
		condType := sa.getNodeType(dw.Condition)
		if condType != "bool" && condType != "" {
			sa.addError("1563",
				fmt.Sprintf("Do-while condition must be boolean, got '%s'", condType),
				dw.GetLine(), dw.GetColumn(), sa.CurrentFile)
		}
		sa.analyzeNode(dw.Condition)
	}
	return dw
}

// analyzeAwait — await работает на call и identifier.
func (sa *SemanticAnalyzer) analyzeAwait(aw *front.AwaitExpr) front.Node {
	switch e := aw.Expr.(type) {
	case *front.CallExpr:
		lookupName := sa.callLookupName(e)
		if sa.resolveFunction(lookupName) == nil {
			sa.addError("1518", fmt.Sprintf("Undefined function '%s'", lookupName),
				aw.GetLine(), aw.GetColumn(), sa.CurrentFile)
			return aw
		}
		sa.analyzeCall(e)
	case *front.Ident:
		sym := sa.CurrentScope.Resolve(e.Name)
		if sym == nil {
			sa.addError("1514", fmt.Sprintf("Undefined identifier '%s'", e.Name),
				aw.GetLine(), aw.GetColumn(), sa.CurrentFile)
			return aw
		}
		if sym.Type == "char" {
			sa.addError("0663", "Cannot await on 'char' variable — 'char' has no notready state",
				aw.GetLine(), aw.GetColumn(), sa.CurrentFile)
			return aw
		}
	default:
		sa.addError("0663", "'await' requires a function call or a variable",
			aw.GetLine(), aw.GetColumn(), sa.CurrentFile)
	}
	return aw
}

// arrayArgCompatible — совместимость массива-аргумента с массивом-параметром.
// Голый "arr" == "arr[any]"; параметр arr[any] принимает любой массив.
func (sa *SemanticAnalyzer) arrayArgCompatible(paramType, argType string) bool {
	pe := utils.ParseArrayElemType(paramType)
	ae := utils.ParseArrayElemType(argType)
	if pe == "" {
		pe = "any"
	}
	if ae == "" {
		ae = "any"
	}
	if pe == "any" || pe == ae {
		return true
	}
	if utils.IsArrayType(pe) && utils.IsArrayType(ae) {
		return sa.arrayArgCompatible(pe, ae)
	}
	return false
}
