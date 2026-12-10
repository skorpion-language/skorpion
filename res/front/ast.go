package front

import "strings"

type NodeType string

const (
	NODE_PROGRAM        NodeType = "Program"
	NODE_FUNCTION       NodeType = "Function"
	NODE_VAR_DECL       NodeType = "VarDecl"
	NODE_ASSIGN         NodeType = "Assign"
	NODE_BINARY         NodeType = "Binary"
	NODE_UNARY          NodeType = "Unary"
	NODE_CALL           NodeType = "Call"
	NODE_RETURN         NodeType = "Return"
	NODE_BLOCK          NodeType = "Block"
	NODE_IDENT          NodeType = "Ident"
	NODE_NUMBER         NodeType = "Number"
	NODE_STRING         NodeType = "String"
	NODE_IF             NodeType = "If"
	NODE_ELSIF          NodeType = "Elsif"
	NODE_CASE           NodeType = "Case"
	NODE_CASE_BRANCH    NodeType = "CaseBranch"
	NODE_WHILE          NodeType = "While"
	NODE_FOR            NodeType = "For"
	NODE_TYPEOF         NodeType = "TypeOf"
	NODE_ARRAY_LITERAL  NodeType = "ArrayLiteral"
	NODE_ARRAY_INDEX    NodeType = "ArrayIndex"
	NODE_ARRAY_LENGTH   NodeType = "ArrayLength"
	NODE_ARRAY_ADD      NodeType = "ArrayAdd"
	NODE_IMPORT         NodeType = "Import"
	NODE_INCLUDE_C      NodeType = "IncludeC"
	NODE_RANGE          NodeType = "Range"
	NODE_CALL_RANGE     NodeType = "CallRange"
	NODE_TERNARY        NodeType = "Ternary"
	NODE_ERROR_DECL     NodeType = "ErrorDecl"
	NODE_ERROR_FIELD    NodeType = "ErrorField"
	NODE_ERROR_INSTANCE NodeType = "ErrorInstance"
	NODE_THROW          NodeType = "Throw"
	NODE_BREAK          NodeType = "Break"
	NODE_CONTINUE       NodeType = "Continue"
	NODE_DO_WHILE       NodeType = "DoWhile"
	NODE_FIELD_ACCESS   NodeType = "FieldAccess"
	NODE_TRY            NodeType = "Try"
	NODE_CATCH          NodeType = "Catch"
	NODE_AWAIT_EXPR     NodeType = "AwaitExpr"
	NODE_NOT_READY      NodeType = "NotReady"
	NODE_DEFER          NodeType = "Defer"
)

type Node interface {
	GetType() NodeType
	GetLine() int
	GetColumn() int
}

type TypedNode interface {
	Node
	GetTypeString() string
}

// ============================================================================
// Position — базовая структура для всех узлов
// ============================================================================

type Position struct {
	Line   int
	Column int
}

func (p Position) GetLine() int   { return p.Line }
func (p Position) GetColumn() int { return p.Column }

// ============================================================================
// Program
// ============================================================================

type Program struct {
	Position
	Imports        []*Import
	Functions      []*Function
	ErrorDecls     []*ErrorDecl
	GlobalVars     []*VarDecl
	AllFunctions   []*Function
	GlobalIncludeC []string
}

func (p *Program) GetType() NodeType { return NODE_PROGRAM }

// ============================================================================
// Import
// ============================================================================

type Import struct {
	Position
	Path  string
	Alias string
	All   bool
	IsLib bool
}

func (i *Import) GetType() NodeType { return NODE_IMPORT }

// ============================================================================
// Function
// ============================================================================

type Function struct {
	Position
	NamePos       Position
	Name          string
	ReturnType    string
	ReturnUnion   []string
	Params        []*Param
	Body          *Block
	IsExport      bool
	IsAsync       bool
	File          string
	Module        string
	Deprecated    bool
	DeprecatedTip string
}

type AwaitExpr struct {
	Position
	Expr Node
}

func (a *AwaitExpr) GetType() NodeType { return NODE_AWAIT_EXPR }

func (f *Function) GetType() NodeType { return NODE_FUNCTION }

func (f *Function) GetNameLine() int   { return f.NamePos.Line }
func (f *Function) GetNameColumn() int { return f.NamePos.Column }

// ============================================================================
// NotReady — литерал 'notready' (внутреннее состояние async-значения).
// ============================================================================

type NotReady struct {
	Position
}

func (n *NotReady) GetType() NodeType     { return NODE_NOT_READY }
func (n *NotReady) GetTypeString() string { return "void" }

// ============================================================================
// Param
// ============================================================================

type Param struct {
	Position
	Name         string
	Type         string
	CurrentType  string
	DefaultValue Node
	IsVariadic   bool
}

func (p *Param) GetType() NodeType { return "Param" }

// HasDefault сообщает, есть ли у параметра default-значение.
// Раньше объявлен в lexer.go — не место для метода AST-узла.
func (p *Param) HasDefault() bool { return p.DefaultValue != nil }

// ============================================================================
// Block
// ============================================================================

type Block struct {
	Position
	Statements []Node
}

func (b *Block) GetType() NodeType { return NODE_BLOCK }

// ============================================================================
// TernaryExpr
// ============================================================================

type TernaryExpr struct {
	Position
	Condition Node
	Then      Node
	Else      Node
}

func (t *TernaryExpr) GetType() NodeType { return NODE_TERNARY }

// ============================================================================
// TypeOf
// ============================================================================

type TypeOf struct {
	Position
	Expr Node
}

func (t *TypeOf) GetType() NodeType { return NODE_TYPEOF }

// ============================================================================
// ArrayLiteral
// ============================================================================

type ArrayLiteral struct {
	Position
	Elements []Node
}

func (a *ArrayLiteral) GetType() NodeType { return NODE_ARRAY_LITERAL }

// ============================================================================
// ArrayIndex
// ============================================================================

type ArrayIndex struct {
	Position
	Name  string
	Index Node
}

func (a *ArrayIndex) GetType() NodeType { return NODE_ARRAY_INDEX }

// ============================================================================
// ArrayLength
// ============================================================================

type ArrayLength struct {
	Position
	Name string
}

func (a *ArrayLength) GetType() NodeType { return NODE_ARRAY_LENGTH }

// ============================================================================
// ArrayAdd
// ============================================================================

type ArrayAdd struct {
	Position
	Name string
	Elem Node
}

func (a *ArrayAdd) GetType() NodeType { return NODE_ARRAY_ADD }

// ============================================================================
// DictLiteral — {name: value, age: value}
// ============================================================================

type DictElement struct {
	Position
	Key         string
	IsStringKey bool
	Value       Node
}

func (d *DictElement) GetType() NodeType { return "DictElement" }

type DictLiteral struct {
	Position
	Elements []*DictElement
}

func (d *DictLiteral) GetType() NodeType { return "DictLiteral" }

// ============================================================================
// DictIndex — d["key"]
// ============================================================================

type DictIndex struct {
	Position
	Object string
	Key    Node
}

func (d *DictIndex) GetType() NodeType { return "DictIndex" }

// ============================================================================
// VarDecl
// ============================================================================

type VarDecl struct {
	Position
	Name        string
	Type        string
	CurrentType string
	ElemType    string
	Expr        Node
	IsArray     bool
	IsConst     bool
	IsExport    bool
}

func (v *VarDecl) GetType() NodeType     { return NODE_VAR_DECL }
func (v *VarDecl) GetTypeString() string { return v.Type }

// ============================================================================
// Assign
// ============================================================================

type Assign struct {
	Position
	Name  string
	Field string
	Index Node
	Expr  Node
	Op    string
}

func (a *Assign) GetType() NodeType { return NODE_ASSIGN }

// ============================================================================
// BinaryExpr
// ============================================================================

type BinaryExpr struct {
	Position
	Left  Node
	Op    string
	Right Node
}

func (b *BinaryExpr) GetType() NodeType { return NODE_BINARY }

// ============================================================================
// UnaryExpr
// ============================================================================

type UnaryExpr struct {
	Position
	Op   string
	Expr Node
}

func (u *UnaryExpr) GetType() NodeType { return NODE_UNARY }
func (u *UnaryExpr) GetTypeString() string {
	if u.Op == "$" {
		return "string"
	}
	return "int"
}

// ============================================================================
// RangeExpr
// ============================================================================

type RangeExpr struct {
	Position
	Start Node
	End   Node
}

func (r *RangeExpr) GetType() NodeType { return NODE_RANGE }

// ============================================================================
// CallRangeExpr
// ============================================================================

type CallRangeExpr struct {
	Position
	Name  string
	Range *RangeExpr
	Extra []Node
}

func (c *CallRangeExpr) GetType() NodeType { return NODE_CALL_RANGE }

// ============================================================================
// CallExpr
// ============================================================================

type CallExpr struct {
	Position
	Name         string
	Args         []Node
	Receiver     string
	ReceiverNode Node
}

func (c *CallExpr) GetType() NodeType { return NODE_CALL }

// ============================================================================
// ReturnStmt
// ============================================================================

type ReturnStmt struct {
	Position
	Expr Node
}

func (r *ReturnStmt) GetType() NodeType { return NODE_RETURN }

// ============================================================================
// Ident
// ============================================================================

type Ident struct {
	Position
	Name string
}

func (i *Ident) GetType() NodeType { return NODE_IDENT }

// ============================================================================
// Number
// ============================================================================

type Number struct {
	Position
	Value string
}

func (n *Number) GetType() NodeType { return NODE_NUMBER }
func (n *Number) GetTypeString() string {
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
}

// ============================================================================
// DeferStmt — defer func(args)
// ============================================================================

type DeferStmt struct {
	Position
	CallExpr *CallExpr
}

func (d *DeferStmt) GetType() NodeType { return NODE_DEFER }

// ============================================================================
// FormatExpr — постфиксный формат ^Nf или ^X...
// ============================================================================

type FormatExpr struct {
	Position
	Expr    Node
	Mode    string // "Nf" или "X"
	N       int    // для "Nf": точность
	TrimSet string // для "X": набор символов, напр. "9" или "18"
}

func (f *FormatExpr) GetType() NodeType { return "FormatExpr" }

// ============================================================================
// String
// ============================================================================

type String struct {
	Position
	Value string
}

func (s *String) GetType() NodeType     { return NODE_STRING }
func (s *String) GetTypeString() string { return "string" }

// ============================================================================
// CharLiteral
// ============================================================================

type CharLiteral struct {
	Position
	Value byte
}

func (c *CharLiteral) GetType() NodeType     { return "CharLiteral" }
func (c *CharLiteral) GetTypeString() string { return "char" }

// ============================================================================
// Null
// ============================================================================

type NullLiteral struct {
	Position
}

func (n *NullLiteral) GetType() NodeType     { return "Null" }
func (n *NullLiteral) GetTypeString() string { return "void" }

// ============================================================================
// IfStmt
// ============================================================================

type IfStmt struct {
	Position
	Condition Node
	Then      *Block
	Elsifs    []*Elsif
	Else      *Block
}

type Elsif struct {
	Position
	Condition Node
	Then      *Block
}

func (i *IfStmt) GetType() NodeType { return NODE_IF }
func (e *Elsif) GetType() NodeType  { return NODE_ELSIF }

// ============================================================================
// CaseStmt
// ============================================================================

type CaseStmt struct {
	Position
	Value    Node
	Branches []*CaseBranch
	Default  *Block
}

type CaseBranch struct {
	Position
	Patterns []Node
	Body     *Block
}

func (c *CaseStmt) GetType() NodeType   { return NODE_CASE }
func (c *CaseBranch) GetType() NodeType { return NODE_CASE_BRANCH }

// ============================================================================
// WhileStmt
// ============================================================================

type WhileStmt struct {
	Position
	Condition Node
	Body      *Block
}

func (w *WhileStmt) GetType() NodeType { return NODE_WHILE }

// ============================================================================
// ForInStmt — for (T x in iterable) { ... }
// ============================================================================

type ForInStmt struct {
	Position
	VarType  string
	VarName  string
	Iterable Node
	Body     *Block
}

func (f *ForInStmt) GetType() NodeType { return NODE_FOR }

// ============================================================================
// IncludeC
// ============================================================================

type IncludeC struct {
	Position
	Code string
}

func (i *IncludeC) GetType() NodeType { return NODE_INCLUDE_C }

// ============================================================================
// IknowIdoBlock
// ============================================================================

type IknowIdoBlock struct {
	Position
	Body *Block
}

func (b *IknowIdoBlock) GetType() NodeType { return "IknowIdo" }

// ============================================================================
// UnicodeLiteral
// ============================================================================

type UnicodeLiteral struct {
	Position
	Codepoint uint32
}

func (u *UnicodeLiteral) GetType() NodeType     { return "UnicodeLiteral" }
func (u *UnicodeLiteral) GetTypeString() string { return "char" }

// ============================================================================
// ErrorDecl — объявление типа ошибки
// ============================================================================

type ErrorDecl struct {
	Position
	Name   string
	Fields []*ErrorField
	Parent string
	Module string
}

func (e *ErrorDecl) GetType() NodeType { return NODE_ERROR_DECL }

type ErrorField struct {
	Position
	Name         string
	Type         string
	DefaultValue Node
}

func (e *ErrorField) GetType() NodeType { return NODE_ERROR_FIELD }

// ============================================================================
// ErrorInstance
// ============================================================================

type ErrorInstance struct {
	Position
	TypeName string
	Fields   map[string]Node
}

func (e *ErrorInstance) GetType() NodeType { return NODE_ERROR_INSTANCE }

type ThrowStmt struct {
	Position
	Expr Node
}

func (t *ThrowStmt) GetType() NodeType { return NODE_THROW }

type FieldAccess struct {
	Position
	Object string
	Field  string
}

func (f *FieldAccess) GetType() NodeType { return NODE_FIELD_ACCESS }
func (f *FieldAccess) Name() string      { return f.Field }

type TryStmt struct {
	Position
	Body    *Block
	Catches []*CatchClause
}

func (t *TryStmt) GetType() NodeType { return NODE_TRY }

type CatchClause struct {
	Position
	TypeName string
	VarName  string
	Body     *Block
}

func (c *CatchClause) GetType() NodeType { return NODE_CATCH }

// ============================================================================
// BreakStmt / ContinueStmt / DoWhileStmt / PostfixExpr
// ============================================================================

type BreakStmt struct {
	Position
}

func (b *BreakStmt) GetType() NodeType { return NODE_BREAK }

type ContinueStmt struct {
	Position
}

func (c *ContinueStmt) GetType() NodeType { return NODE_CONTINUE }

type DoWhileStmt struct {
	Position
	Body      *Block
	Condition Node
}

func (d *DoWhileStmt) GetType() NodeType { return NODE_DO_WHILE }

type PostfixExpr struct {
	Position
	VarName string
	Op      string // "++" или "--"
}

func (p *PostfixExpr) GetType() NodeType { return "Postfix" }
