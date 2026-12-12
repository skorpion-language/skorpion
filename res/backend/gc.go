package backend

import (
	"sort"
	"strings"

	"skrp/res/front"
	"skrp/res/utils"
)

// ============================================================================
// GC Analyzer — умный compile-time GC на основе free()
// ============================================================================

type GCAnalyzer struct {
	Program *front.Program
	IR      *IRProgram
}

func NewGCAnalyzer(prog *front.Program) *GCAnalyzer {
	return &GCAnalyzer{Program: prog}
}

func (gc *GCAnalyzer) Analyze(ir *IRProgram) *IRProgram {
	gc.IR = ir
	for i := range ir.Functions {
		gc.analyzeFunction(&ir.Functions[i])
	}
	return ir
}

// ============================================================================
// Основной анализ функции
// ============================================================================

func (gc *GCAnalyzer) analyzeFunction(fn *IRFunction) {
	variables := gc.collectVariables(fn)
	if len(variables) == 0 {
		return
	}

	deferCopySet := make(map[string]bool)
	for _, c := range fn.DeferCopies {
		deferCopySet[c] = true
	}
	filtered := []string{}
	for _, v := range variables {
		if !deferCopySet[v] {
			filtered = append(filtered, v)
		}
	}
	variables = filtered
	if len(variables) == 0 {
		return
	}

	owners, allocated := gc.findOwners(fn, variables)

	// Регистрация должна опережать анализ жизней: она добавляет инструкции.
	gc.registerTryOwners(fn, owners)

	refVars := []string{}
	for _, v := range variables {
		if owners[v] {
			refVars = append(refVars, v)
		}
	}
	if len(refVars) == 0 {
		return
	}

	cfg := gc.buildCFG(fn)
	lifetimes := gc.analyzeLifetimes(fn, cfg, refVars)

	// Заимствованные виды (dict_get / array_get) продлевают жизнь владельца.
	borrows := gc.collectBorrows(fn)
	gc.extendBorrowedLifetimes(fn, cfg, lifetimes, borrows)

	cycles := gc.detectCycles(fn, refVars)
	gc.insertFrees(fn, cfg, lifetimes, cycles, refVars, owners, allocated, borrows)
}

// ============================================================================
// Заимствование (borrow)
//
// OpDictGet и OpArrayGet не копируют payload: результат указывает внутрь
// словаря/массива. Такой результат — не владелец, но он продлевает жизнь
// владельца до своего последнего использования.
// ============================================================================

// collectBorrows — borrower -> владелец (прямая связь).
func (gc *GCAnalyzer) collectBorrows(fn *IRFunction) map[string]string {
	borrows := make(map[string]string)

	for _, ins := range fn.Instructions {
		if ins.Result == "" || ins.Arg1 == "" || ins.Result == ins.Arg1 {
			continue
		}
		switch ins.Op {
		case OpDictGet:
			borrows[ins.Result] = ins.Arg1
		case OpArrayGet:
			// string_utf8 — sk_string_char_at выделяет новую строку, это владение.
			if ins.Metadata == "string_utf8" {
				continue
			}
			if gc.isHeapType(ins.ReturnType) {
				borrows[ins.Result] = ins.Arg1
			}
		}
	}

	// any x = d.key — x тоже вид на d. OpCopy сюда не попадает: это deep copy.
	for changed := true; changed; {
		changed = false
		for _, ins := range fn.Instructions {
			if ins.Op != OpAssign {
				continue
			}
			if ins.Result == "" || ins.Arg1 == "" || ins.Result == ins.Arg1 {
				continue
			}
			if _, exists := borrows[ins.Result]; exists {
				continue
			}
			if owner, ok := borrows[ins.Arg1]; ok {
				borrows[ins.Result] = owner
				changed = true
			}
		}
	}
	return borrows
}

// borrowRoot — корневой владелец по цепочке заимствований.
func (gc *GCAnalyzer) borrowRoot(borrows map[string]string, v string) string {
	seen := make(map[string]bool)
	for {
		owner, ok := borrows[v]
		if !ok || owner == v || seen[owner] {
			return v
		}
		seen[v] = true
		v = owner
	}
}

// borrowerLiveAfter — читается ли после инструкции after хоть один вид на owner.
func (gc *GCAnalyzer) borrowerLiveAfter(fn *IRFunction, after int, owner string, borrows map[string]string) bool {
	for borrower := range borrows {
		if gc.borrowRoot(borrows, borrower) != owner {
			continue
		}
		if gc.hasLaterRead(fn, after, borrower) {
			return true
		}
	}
	return false
}

// extendBorrowedLifetimes — сдвигает LastInst владельца до последнего
// использования любого его вида и пересчитывает флаги loop/branch.
func (gc *GCAnalyzer) extendBorrowedLifetimes(
	fn *IRFunction,
	cfg *CFG,
	lifetimes map[string]*Lifetime,
	borrows map[string]string,
) {
	if len(borrows) == 0 {
		return
	}

	lastUse := make(map[string]int, len(borrows))
	for name := range borrows {
		lastUse[name] = -1
	}
	returned := make(map[string]bool)

	for i := range fn.Instructions {
		ins := &fn.Instructions[i]
		for name := range lastUse {
			if i > lastUse[name] && gc.usesVariable(ins, name) {
				lastUse[name] = i
			}
		}
		if ins.Op == OpRet && ins.Arg1 != "" {
			returned[ins.Arg1] = true
		}
	}

	for borrower, last := range lastUse {
		owner := gc.borrowRoot(borrows, borrower)
		if owner == borrower {
			continue
		}
		lt, ok := lifetimes[owner]
		if !ok {
			continue
		}
		if last > lt.LastInst {
			lt.LastInst = last
			lt.LastBlock = gc.findBlockForInst(cfg, last)
		}
		// Возврат заимствованного вида наружу: владельца освободить нельзя.
		if returned[borrower] {
			lt.Returned = true
		}
	}

	for _, lt := range lifetimes {
		if lt.LastBlock < 0 || lt.LastBlock >= len(cfg.Blocks) {
			continue
		}
		lt.InLoop = gc.isInLoop(cfg, lt.LastBlock)
		lt.InBranch = len(cfg.Blocks[lt.LastBlock].Predecessors) > 1
	}
}

// ============================================================================
// 1. Сбор переменных (по IRLocal.Type)
// ============================================================================

func (gc *GCAnalyzer) collectVariables(fn *IRFunction) []string {
	variables := []string{}

	for _, local := range fn.Locals {
		if gc.isHeapType(local.Type) {
			variables = append(variables, local.Name)
		}
	}

	return variables
}

func (gc *GCAnalyzer) isHeapType(t string) bool {
	if t == "any" || utils.IsUnionType(t) {
		return true
	}
	if strings.Contains(t, "string") {
		return true
	}
	if strings.Contains(t, "arr") {
		return true
	}
	if strings.Contains(t, "dict") {
		return true
	}
	if strings.Contains(t, "error_ptr") {
		return true
	}
	return false
}

// ============================================================================
// 2. Определение владельцев памяти
// ============================================================================

func (gc *GCAnalyzer) findOwners(fn *IRFunction, variables []string) (map[string]bool, map[string]bool) {
	allocated := make(map[string]bool)

	// Async: out-переменная владеет результатом, если тип heap.
	for _, ins := range fn.Instructions {
		if ins.Op == OpAwaitStart && ins.Arg1 != "" && gc.isHeapType(ins.Metadata) {
			allocated[ins.Arg1] = true
		}
	}

	for _, ins := range fn.Instructions {
		if ins.Result == "" {
			continue
		}
		switch ins.Op {
		case OpConstString, OpArrayNew, OpDictNew,
			OpConcat, OpConcatCC, OpConcatCS, OpConcatSC, OpConcatAll,
			OpCopy:
			allocated[ins.Result] = true
		case OpCall:
			if gc.callReturnsOwned(ins.Arg1) {
				allocated[ins.Result] = true
			}
		case OpCast:
			if ins.ReturnType == "string" {
				allocated[ins.Result] = true
			}
		case OpUnwrapAny:
			// any_to_string / any_to_arr / any_to_dict аллоцируют (dict — после правки C).
			if ins.ReturnType == "string" || ins.ReturnType == "dict" ||
				ins.ReturnType == "arr" || utils.IsArrayType(ins.ReturnType) {
				allocated[ins.Result] = true
			}
		case OpArrayGet:
			// sk_string_char_at выделяет новую строку на каждой итерации.
			if ins.Metadata == "string_utf8" {
				allocated[ins.Result] = true
			}
		case OpWrapAny:
			t := ins.Metadata
			if t == "string" || t == "string_take" || t == "dict_take" ||
				strings.Contains(t, "arr") || strings.Contains(t, "dict") {
				allocated[ins.Result] = true
			}
		}
	}

	changed := true
	for changed {
		changed = false
		for _, ins := range fn.Instructions {
			if ins.Op != OpAssign && ins.Op != OpCopy {
				continue
			}
			if ins.Arg1 == "" || ins.Result == "" {
				continue
			}
			if allocated[ins.Arg1] && !allocated[ins.Result] {
				allocated[ins.Result] = true
				changed = true
			}
		}
	}

	// Алиасные присваивания (string b = a) превращаем в глубокую копию,
	// если источник ещё читается позже — иначе двойное освобождение.
	gc.rewriteAliasingAssigns(fn, allocated)

	moved := make(map[string]bool)
	for _, ins := range fn.Instructions {
		// ВАЖНО: OpCopy НЕ перемещает владение — копия независима.
		if ins.Op == OpAssign &&
			ins.Arg1 != "" && ins.Result != "" && ins.Result != ins.Arg1 {
			moved[ins.Arg1] = true
		}
		if ins.Op == OpFieldSet && ins.Arg3 != "" {
			moved[ins.Arg3] = true
		}
		if ins.Op == OpDictSet {
			if ins.Arg3 != "" {
				moved[ins.Arg3] = true
			}
			// codegen сам освобождает ключ после sk_dict_set.
			if ins.Arg2 != "" {
				moved[ins.Arg2] = true
			}
		}
		// codegen сам освобождает строковый элемент после push (push копирует).
		if ins.Op == OpArrayPush && ins.Metadata == "string" && ins.Arg2 != "" {
			moved[ins.Arg2] = true
		}
		if ins.Op == OpDefer && ins.Arg2 != "" {
			for _, v := range strings.Split(ins.Arg2, ",") {
				v = strings.TrimSpace(v)
				if v != "" {
					moved[v] = true
				}
			}
		}
		if ins.Op == OpWrapAny && ins.Arg1 != "" &&
			(ins.Metadata == "string_take" || ins.Metadata == "dict_take") {
			moved[ins.Arg1] = true
		}
	}

	// Какие параметры callee забирает себе (для async-обёрток).
	fn.ConsumedParams = make(map[int]bool)
	for idx, p := range fn.Params {
		if moved[p.Name] {
			fn.ConsumedParams[idx] = true
		}
	}

	owners := make(map[string]bool)
	for _, v := range variables {
		if allocated[v] && !moved[v] {
			owners[v] = true
		}
	}
	return owners, allocated
}

func (gc *GCAnalyzer) rewriteAliasingAssigns(fn *IRFunction, allocated map[string]bool) {
	for i := range fn.Instructions {
		ins := &fn.Instructions[i]
		if ins.Op != OpAssign || ins.Arg1 == "" || ins.Result == "" || ins.Result == ins.Arg1 {
			continue
		}
		if !allocated[ins.Arg1] {
			continue
		}
		destType := gc.findVarSkType(fn, ins.Result)
		if !gc.isHeapType(destType) {
			continue
		}
		if gc.hasLaterRead(fn, i, ins.Arg1) {
			ins.Op = OpCopy
			ins.ReturnType = destType
		}
	}
}

func (gc *GCAnalyzer) hasLaterRead(fn *IRFunction, after int, v string) bool {
	for j := after + 1; j < len(fn.Instructions); j++ {
		ins := &fn.Instructions[j]
		switch ins.Op {
		case OpFreeString, OpFreeArray, OpFreeDict, OpFreeAny:
			continue
		}
		if gc.containsToken(ins.Arg1, v) || gc.containsToken(ins.Arg2, v) || gc.containsToken(ins.Arg3, v) {
			return true
		}
	}
	return false
}

// findLoopGoto — индекс обратного goto цикла, в котором лежит блок blockID (или -1).
// ВАЖНО: сканируем от НАЧАЛА блока. Обратный goto обычно является его ПОСЛЕДНЕЙ
// инструкцией (индекс End), и старт с End+1 его пропускает.
func (gc *GCAnalyzer) findLoopGoto(fn *IRFunction, cfg *CFG, blockID int) int {
	if blockID < 0 || blockID >= len(cfg.Blocks) {
		return -1
	}
	for i := cfg.Blocks[blockID].Start; i < len(fn.Instructions); i++ {
		if fn.Instructions[i].Op != OpGoto {
			continue
		}
		target := gc.findLabel(fn, fn.Instructions[i].Arg1)
		if target >= 0 && target < cfg.Blocks[blockID].Start {
			return i
		}
	}
	return -1
}

func (gc *GCAnalyzer) callReturnsOwned(cName string) bool {
	// Сначала ищем C-функцию
	if owned, ok := gc.IR.CFunctionOwnership[cName]; ok {
		return owned
	}
	// Потом — .sk-функцию
	for _, fn := range gc.IR.Functions {
		if fn.CName == cName {
			return fn.ReturnsOwned
		}
	}
	return false
}

// ============================================================================
// 3. Построение CFG
// ============================================================================

type BasicBlock struct {
	ID           int
	Start        int
	End          int
	Successors   []int
	Predecessors []int
	IsReturn     bool
}

type CFG struct {
	Blocks     []*BasicBlock
	LabelToBlk map[string]int
	BlkToLabel map[int]string
}

func (gc *GCAnalyzer) buildCFG(fn *IRFunction) *CFG {
	cfg := &CFG{
		Blocks:     []*BasicBlock{},
		LabelToBlk: make(map[string]int),
		BlkToLabel: make(map[int]string),
	}

	leaders := make(map[int]bool)
	leaders[0] = true

	for i, ins := range fn.Instructions {
		switch ins.Op {
		case OpLabel:
			leaders[i] = true
			cfg.LabelToBlk[ins.Result] = -1
		case OpIf:
			if i+1 < len(fn.Instructions) {
				leaders[i+1] = true
			}
			leaders[gc.findLabel(fn, ins.Arg1)] = true
			leaders[gc.findLabel(fn, ins.Arg2)] = true
		case OpGoto:
			if i+1 < len(fn.Instructions) {
				leaders[i+1] = true
			}
			leaders[gc.findLabel(fn, ins.Arg1)] = true
		case OpRet:
			if i+1 < len(fn.Instructions) {
				leaders[i+1] = true
			}
		}
	}

	sortedLeaders := []int{}
	for l := range leaders {
		sortedLeaders = append(sortedLeaders, l)
	}
	sort.Ints(sortedLeaders)

	for i, start := range sortedLeaders {
		end := len(fn.Instructions) - 1
		if i+1 < len(sortedLeaders) {
			end = sortedLeaders[i+1] - 1
		}

		blk := &BasicBlock{ID: i, Start: start, End: end}

		if end >= start && fn.Instructions[end].Op == OpRet {
			blk.IsReturn = true
		}

		cfg.Blocks = append(cfg.Blocks, blk)

		if start < len(fn.Instructions) && fn.Instructions[start].Op == OpLabel {
			label := fn.Instructions[start].Result
			cfg.LabelToBlk[label] = i
			cfg.BlkToLabel[i] = label
		}
	}

	for i, blk := range cfg.Blocks {
		lastIns := fn.Instructions[blk.End]

		switch lastIns.Op {
		case OpRet:
			// нет successors
		case OpGoto:
			if target, ok := cfg.LabelToBlk[lastIns.Arg1]; ok {
				cfg.addEdge(i, target)
			}
		case OpIf:
			if target, ok := cfg.LabelToBlk[lastIns.Arg1]; ok {
				cfg.addEdge(i, target)
			}
			if target, ok := cfg.LabelToBlk[lastIns.Arg2]; ok {
				cfg.addEdge(i, target)
			}
		default:
			if i+1 < len(cfg.Blocks) {
				cfg.addEdge(i, i+1)
			}
		}
	}

	return cfg
}

func (gc *GCAnalyzer) findLabel(fn *IRFunction, label string) int {
	for i, ins := range fn.Instructions {
		if ins.Op == OpLabel && ins.Result == label {
			return i
		}
	}
	return 0
}

func (cfg *CFG) addEdge(from, to int) {
	if from < 0 || from >= len(cfg.Blocks) {
		return
	}
	if to < 0 || to >= len(cfg.Blocks) {
		return
	}

	for _, s := range cfg.Blocks[from].Successors {
		if s == to {
			return
		}
	}

	cfg.Blocks[from].Successors = append(cfg.Blocks[from].Successors, to)
	cfg.Blocks[to].Predecessors = append(cfg.Blocks[to].Predecessors, from)
}

// ============================================================================
// 4. Анализ жизни
// ============================================================================

type Lifetime struct {
	Var       string
	LastBlock int
	LastInst  int
	InLoop    bool
	InBranch  bool
	Returned  bool
	NumUses   int
}

type gcInsertion struct {
	afterInst int
	varName   string
	force     bool
}

func (gc *GCAnalyzer) analyzeLifetimes(fn *IRFunction, cfg *CFG, vars []string) map[string]*Lifetime {
	lifetimes := make(map[string]*Lifetime)
	for _, v := range vars {
		lifetimes[v] = &Lifetime{Var: v, LastBlock: -1, LastInst: -1}
	}

	for i, ins := range fn.Instructions {
		for _, v := range vars {
			if gc.usesVariable(&ins, v) {
				lt := lifetimes[v]
				lt.NumUses++
				if i > lt.LastInst {
					lt.LastInst = i
					lt.LastBlock = gc.findBlockForInst(cfg, i)
				}
			}
		}
	}

	for _, v := range vars {
		lt := lifetimes[v]
		if lt.LastBlock < 0 {
			continue
		}
		if gc.isInLoop(cfg, lt.LastBlock) {
			lt.InLoop = true
		}
		if len(cfg.Blocks[lt.LastBlock].Predecessors) > 1 {
			lt.InBranch = true
		}
	}

	for _, ins := range fn.Instructions {
		if ins.Op == OpRet && ins.Arg1 != "" {
			for _, v := range vars {
				if ins.Arg1 == v {
					lifetimes[v].Returned = true
				}
			}
		}
	}

	return lifetimes
}

func (gc *GCAnalyzer) findBlockForInst(cfg *CFG, instIdx int) int {
	for _, blk := range cfg.Blocks {
		if instIdx >= blk.Start && instIdx <= blk.End {
			return blk.ID
		}
	}
	return -1
}

func (gc *GCAnalyzer) isInLoop(cfg *CFG, blockID int) bool {
	visited := make(map[int]bool)
	return gc.dfs(cfg, blockID, blockID, visited, false)
}

func (gc *GCAnalyzer) dfs(cfg *CFG, current, target int, visited map[int]bool, passedThrough bool) bool {
	if visited[current] {
		return false
	}
	visited[current] = true

	for _, succ := range cfg.Blocks[current].Successors {
		if succ == target {
			if passedThrough || current != target {
				return true
			}
		}
		if gc.dfs(cfg, succ, target, visited, true) {
			return true
		}
	}

	return false
}

func (gc *GCAnalyzer) usesVariable(ins *IRInstruction, varName string) bool {
	if ins.Result == varName {
		return true
	}
	if ins.Arg1 == varName {
		return true
	}
	if ins.Arg2 == varName {
		return true
	}
	if ins.Arg3 == varName {
		return true
	}
	if gc.containsToken(ins.Arg1, varName) {
		return true
	}
	if gc.containsToken(ins.Arg2, varName) {
		return true
	}
	if gc.containsToken(ins.Arg3, varName) {
		return true
	}
	return false
}

func (gc *GCAnalyzer) containsToken(s, token string) bool {
	if s == "" || token == "" {
		return false
	}
	if s == token {
		return true
	}
	idx := 0
	for {
		i := strings.Index(s[idx:], token)
		if i < 0 {
			return false
		}
		i += idx
		leftOK := i == 0 || !isIdentChar(s[i-1])
		rightOK := i+len(token) >= len(s) || !isIdentChar(s[i+len(token)])
		if leftOK && rightOK {
			return true
		}
		idx = i + 1
	}
}

func isIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') ||
		c == '_'
}

// ============================================================================
// 5. Циклические ссылки
// ============================================================================

type Cycle struct {
	Vars []string
}

func (gc *GCAnalyzer) detectCycles(fn *IRFunction, vars []string) []*Cycle {
	graph := make(map[string]map[string]bool)
	for _, v := range vars {
		graph[v] = make(map[string]bool)
	}

	for _, ins := range fn.Instructions {
		if (ins.Op == OpAssign || ins.Op == OpCopy) && ins.Result != "" {
			for _, v := range vars {
				if v == ins.Result {
					continue
				}
				if gc.containsToken(ins.Arg1, v) {
					if graph[ins.Result] == nil {
						graph[ins.Result] = make(map[string]bool)
					}
					graph[ins.Result][v] = true
				}
			}
		}
	}

	cycles := []*Cycle{}
	visited := make(map[string]bool)
	stack := make(map[string]bool)
	path := []string{}

	var dfs func(v string)
	dfs = func(v string) {
		if stack[v] {
			cycleStart := -1
			for i, p := range path {
				if p == v {
					cycleStart = i
					break
				}
			}
			if cycleStart >= 0 {
				cycle := &Cycle{Vars: append([]string{}, path[cycleStart:]...)}
				cycles = append(cycles, cycle)
			}
			return
		}
		if visited[v] {
			return
		}

		visited[v] = true
		stack[v] = true
		path = append(path, v)

		for next := range graph[v] {
			dfs(next)
		}

		path = path[:len(path)-1]
		stack[v] = false
	}

	for _, v := range vars {
		dfs(v)
	}

	return cycles
}

// ============================================================================
// 6. Вставка free
// ============================================================================

func (gc *GCAnalyzer) insertFrees(fn *IRFunction, cfg *CFG, lifetimes map[string]*Lifetime, cycles []*Cycle, vars []string, owners, allocated map[string]bool, borrows map[string]string) {
	cyclicVars := make(map[string]bool)
	for _, c := range cycles {
		for _, v := range c.Vars {
			cyclicVars[v] = true
		}
	}

	insertions := []gcInsertion{}

	// 1) Освобождение по концу времени жизни (уже продлённого через borrows).
	for _, v := range vars {
		lt := lifetimes[v]
		if lt.LastInst < 0 || lt.Returned {
			continue
		}
		if lt.InLoop {
			g := gc.findLoopGoto(fn, cfg, lt.LastBlock)
			if g >= 0 {
				exitAt := -1
				for j := g + 1; j < len(fn.Instructions); j++ {
					if fn.Instructions[j].Op == OpLabel {
						exitAt = j
						break
					}
				}
				if exitAt >= 0 {
					insertions = append(insertions, gcInsertion{afterInst: exitAt, varName: v})
				} else {
					insertions = append(insertions, gcInsertion{afterInst: lifetimesFallback(cfg, lt.LastBlock, fn), varName: v})
				}
			} else {
				insertions = append(insertions, gcInsertion{afterInst: lifetimesFallback(cfg, lt.LastBlock, fn), varName: v})
			}
			continue
		}
		if lt.InBranch {
			insertions = append(insertions, gcInsertion{afterInst: gc.findJoinPoint(fn, cfg, lt.LastBlock), varName: v})
			continue
		}
		insertions = append(insertions, gcInsertion{afterInst: lt.LastInst, varName: v})
	}

	// 2) Переопределение владеющей переменной: освобождаем СТАРОЕ значение
	//    прямо перед ним. Но если заимствованный вид на него ещё читается
	//    ниже — освобождать нельзя (use-after-free), пропускаем.
	for i, ins := range fn.Instructions {
		v := ins.Result
		if v == "" || i == 0 || !owners[v] {
			continue
		}
		if !gc.isHeapType(gc.findVarSkType(fn, v)) {
			continue
		}
		if gc.containsToken(ins.Arg1, v) || gc.containsToken(ins.Arg2, v) || gc.containsToken(ins.Arg3, v) {
			continue
		}
		if gc.borrowerLiveAfter(fn, i, v, borrows) {
			continue
		}
		insertions = append(insertions, gcInsertion{afterInst: i - 1, varName: v, force: true})
	}

	sort.Slice(insertions, func(i, j int) bool {
		return insertions[i].afterInst < insertions[j].afterInst
	})

	gc.applyInsertions(fn, insertions, cyclicVars)
}

// registerTryOwners — страхует владеющие переменные, определённые внутри try.
// При throw обычные free по концу жизни не выполняются (управление уходит
// через longjmp), поэтому переменная регистрируется в cleanup-списке текущего
// фрейма: sk_throw вызовет sk_try_cleanup для всех фреймов.
//
// Регистрируются только владельцы (owners): у moved-переменных payload уже
// передан другому владельцу, и cleanup освободил бы его дважды.
// Повторная регистрация безопасна: cleanup обнуляет указатель после free.
func (gc *GCAnalyzer) registerTryOwners(fn *IRFunction, owners map[string]bool) {
	kindOf := func(t string) string {
		switch {
		case t == "any" || utils.IsUnionType(t):
			return "2"
		case utils.IsArrayType(t) || t == "arr":
			return "1"
		case t == "dict":
			return "3"
		default:
			return "0"
		}
	}
	depth := 0
	registered := make(map[string]bool)
	out := make([]IRInstruction, 0, len(fn.Instructions)+8)
	for _, ins := range fn.Instructions {
		switch ins.Op {
		case OpTryPush:
			depth++
		case OpTryPop:
			if depth > 0 {
				depth--
			}
		case OpTryRegister:
			registered[ins.Arg1] = true
		}
		out = append(out, ins)
		if depth == 0 || ins.Result == "" || registered[ins.Result] {
			continue
		}
		if !owners[ins.Result] {
			continue
		}
		t := gc.findVarSkType(fn, ins.Result)
		if !gc.isHeapType(t) {
			continue
		}
		registered[ins.Result] = true
		out = append(out, IRInstruction{
			Op:       OpTryRegister,
			Arg1:     ins.Result,
			Metadata: kindOf(t),
		})
	}
	fn.Instructions = out
}

func lifetimesFallback(cfg *CFG, blockID int, fn *IRFunction) int {
	if blockID >= 0 && blockID < len(cfg.Blocks) {
		return cfg.Blocks[blockID].End
	}
	return len(fn.Instructions) - 1
}

func (gc *GCAnalyzer) findJoinPoint(fn *IRFunction, cfg *CFG, blockID int) int {
	blk := cfg.Blocks[blockID]
	for i := blk.End + 1; i < len(fn.Instructions); i++ {
		// За throw управления нет: всё после него мертво, free туда ставить
		// нельзя. Ставим в конец текущего блока, перед завершающим переходом.
		if fn.Instructions[i].Op == OpThrow {
			end := blk.End
			if end > blk.Start &&
				(fn.Instructions[end].Op == OpGoto || fn.Instructions[end].Op == OpIf) {
				end--
			}
			return end
		}
		if fn.Instructions[i].Op == OpLabel {
			blkID := cfg.LabelToBlk[fn.Instructions[i].Result]
			if blkID >= 0 && len(cfg.Blocks[blkID].Predecessors) > 1 {
				return i - 1
			}
		}
	}
	return lifetimesFallback(cfg, blockID, fn)
}

func (gc *GCAnalyzer) applyInsertions(fn *IRFunction, insertions []gcInsertion, cyclicVars map[string]bool) {
	insertAfter := make(map[int][]gcInsertion)
	seen := make(map[int]map[string]bool)
	for _, ins := range insertions {
		if ins.afterInst < 0 {
			ins.afterInst = 0
		}
		if seen[ins.afterInst] == nil {
			seen[ins.afterInst] = make(map[string]bool)
		}
		if seen[ins.afterInst][ins.varName] {
			continue
		}
		seen[ins.afterInst][ins.varName] = true
		insertAfter[ins.afterInst] = append(insertAfter[ins.afterInst], ins)
	}

	newInstructions := []IRInstruction{}
	for i, ins := range fn.Instructions {
		isTerminator := ins.Op == OpIf || ins.Op == OpGoto || ins.Op == OpRet || ins.Op == OpThrow

		// 1. Если текущая инструкция — терминатор, то free, назначенные на предыдущую
		// инструкцию (i-1), надо вывести СЕЙЧАС (до терминатора), иначе они попадут
		// в недостижимый код после goto/if/return.
		if isTerminator && i > 0 {
			if list, ok := insertAfter[i-1]; ok {
				for j := len(list) - 1; j >= 0; j-- {
					newInstructions = gc.emitFree(newInstructions, fn, i-1, list[j].varName, cyclicVars, list[j].force)
				}
				delete(insertAfter, i-1)
			}
		}

		// 2. Если свободные назначены на САМУ инструкцию-терминатор (например,
		// переменная условия в OpIf), их тоже надо вывести ДО неё.
		if isTerminator {
			if list, ok := insertAfter[i]; ok {
				for j := len(list) - 1; j >= 0; j-- {
					newInstructions = gc.emitFree(newInstructions, fn, i, list[j].varName, cyclicVars, list[j].force)
				}
				delete(insertAfter, i)
			}
		}

		newInstructions = append(newInstructions, ins)

		// 3. Для обычных инструкций выводим free после них.
		if list, ok := insertAfter[i]; ok {
			for j := len(list) - 1; j >= 0; j-- {
				newInstructions = gc.emitFree(newInstructions, fn, i, list[j].varName, cyclicVars, list[j].force)
			}
		}
	}
	fn.Instructions = newInstructions
}

func (gc *GCAnalyzer) emitFree(out []IRInstruction, fn *IRFunction, i int, v string, cyclicVars map[string]bool, force bool) []IRInstruction {
	if !force && gc.hasFreeAfter(fn, i, v) {
		return out
	}
	skType := gc.findVarSkType(fn, v)
	op := gc.freeOpFor(skType)
	out = append(out, IRInstruction{Op: op, Arg1: v})
	if cyclicVars[v] {
		out = append(out, IRInstruction{Op: OpConstNull, Result: v, ReturnType: skType})
	}
	return out
}

// freeOpFor — какой opcode освобождения использовать для данного Skorpion-типа.
func (gc *GCAnalyzer) freeOpFor(skType string) Opcode {
	if skType == "any" || utils.IsUnionType(skType) {
		return OpFreeAny
	}
	if strings.Contains(skType, "dict") {
		return OpFreeDict
	}
	if strings.Contains(skType, "arr") {
		return OpFreeArray
	}
	return OpFreeString
}

func (gc *GCAnalyzer) findVarSkType(fn *IRFunction, name string) string {
	for _, local := range fn.Locals {
		if local.Name == name {
			return local.Type
		}
	}
	return ""
}

func (gc *GCAnalyzer) hasFreeAfter(fn *IRFunction, idx int, varName string) bool {
	for j := idx + 1; j < len(fn.Instructions); j++ {
		if fn.Instructions[j].Arg1 == varName {
			switch fn.Instructions[j].Op {
			case OpFreeString, OpFreeArray, OpFreeDict, OpFreeAny:
				return true
			}
		}
	}
	return false
}
