package backend

// ============================================================================
// Модель владения для inline C.
//
// Три класса вызовов:
//   cOwnAllocators — всегда производят владеющее значение (копия/аллокация);
//   cOwnTransfer   — владеют ровно тогда, когда владеет аргумент (обёртки);
//   cOwnBorrowed   — никогда не владеют (заимствование/скалярная упаковка).
//
// Скалярные any_* намеренно НЕ владеющие: они не выделяют память, а free для
// них — no-op. Иначе функция с путём `return any_null()` ошибочно считалась бы
// владеющей, и её заимствованный результат освобождался бы дважды.
// ============================================================================

type cOwnershipResolver func(name string) (owned bool, known bool)

var cOwnAllocators = map[string]bool{
	"malloc": true, "calloc": true, "realloc": true, "strdup": true,

	"sk_string_new": true, "sk_string_new_take": true,
	"sk_string_concat": true, "sk_string_to_string": true,
	"sk_char_to_string": true, "sk_char_add_char": true,
	"sk_char_add_string": true, "sk_string_add_char": true,

	"sk_int_to_string": true, "sk_uwee_to_string": true,
	"sk_wee_to_string": true, "sk_long_to_string": true,
	"sk_float_to_string": true, "sk_double_to_string": true,
	"sk_bool_to_string":  true,
	"sk_array_to_string": true, "sk_arr_to_string": true,
	"sk_array_bytes_to_string": true,

	"sk_array_new": true, "sk_array_copy": true,
	"sk_array_deep_copy": true, "sk_range_new": true,
	"sk_dict_new": true, "sk_dict_deep_copy": true,
	"sk_any_deep_copy": true,

	"any_string": true, "any_string_take": true, "any_arr": true,
	"any_to_string": true, "any_to_arr": true, "any_to_dict": true,
}

var cOwnTransfer = map[string]bool{
	"sk_arr_new": true, "sk_dict_ref_new": true, "any_dict": true,
}

var cOwnBorrowed = map[string]bool{
	"SK_LITERAL":   true,
	"sk_array_get": true, "sk_dict_get": true,
	"sk_string_unwrap": true, "sk_arr_unwrap": true,
	"sk_int_unwrap": true, "sk_float_unwrap": true,
	"sk_double_unwrap": true, "sk_bool_unwrap": true,
	"any_int": true, "any_float": true, "any_double": true,
	"any_bool": true, "any_char": true, "any_null": true,
}

// cExprOwned — владеет ли выражение heap-памятью.
// Каждый рекурсивный вызов строго уменьшает число токенов.
func cExprOwned(toks []cToken, owned map[string]bool, resolve cOwnershipResolver) bool {
	t := cStripParens(toks)
	if len(t) == 0 {
		return false
	}

	isPunct := func(ts []cToken, k int, text string) bool {
		return ts[k].Kind == cTokPunct && ts[k].Text == text
	}

	if q := cTopLevel(t, func(ts []cToken, k int) bool { return isPunct(ts, k, "?") }); len(q) > 0 {
		rest := t[q[0]+1:]
		colon := cTopLevel(rest, func(ts []cToken, k int) bool { return isPunct(ts, k, ":") })
		if len(colon) > 0 {
			return cExprOwned(rest[:colon[0]], owned, resolve) ||
				cExprOwned(rest[colon[0]+1:], owned, resolve)
		}
		return cExprOwned(rest, owned, resolve)
	}

	if parts := cSplitTop(t, ","); len(parts) > 1 {
		return cExprOwned(parts[len(parts)-1], owned, resolve)
	}

	if t[0].Kind == cTokPunct && t[0].Text == "(" {
		j := cMatch(t, 0, "(", ")")
		if j > 0 && j < len(t)-1 && cLooksLikeType(t[1:j]) {
			return cExprOwned(t[j+1:], owned, resolve)
		}
	}

	if t[0].Kind == cTokPunct {
		switch t[0].Text {
		case "*":
			return cExprOwned(t[1:], owned, resolve)
		case "{":
			if cMatch(t, 0, "{", "}") != len(t)-1 {
				return false
			}
			for _, el := range cSplitTop(t[1:len(t)-1], ",") {
				if eq := cTopLevel(el, cIsAssign); len(eq) > 0 {
					el = el[eq[0]+1:]
				}
				if cExprOwned(el, owned, resolve) {
					return true
				}
			}
			return false
		}
		return false
	}

	if t[0].Kind != cTokIdent {
		return false
	}
	name := t[0].Text
	if len(t) == 1 {
		return owned[name]
	}

	if t[1].Kind == cTokPunct && t[1].Text == "(" {
		j := cMatch(t, 1, "(", ")")
		if j < 0 {
			j = len(t)
		}
		var args [][]cToken
		if j > 2 {
			for _, a := range cSplitTop(t[2:j], ",") {
				if len(a) > 0 {
					args = append(args, a)
				}
			}
		}
		anyArgOwned := func() bool {
			for _, a := range args {
				if cExprOwned(a, owned, resolve) {
					return true
				}
			}
			return false
		}
		switch {
		case cOwnAllocators[name]:
			return true
		case cOwnBorrowed[name]:
			return false
		case cOwnTransfer[name]:
			return anyArgOwned()
		}
		if resolve != nil {
			if v, known := resolve(name); known {
				return v
			}
		}
		return anyArgOwned()
	}

	if t[1].Kind == cTokPunct && (t[1].Text == "." || t[1].Text == "->" || t[1].Text == "[") {
		return owned[name]
	}
	return false
}

// cIsInitializerBrace отличает инициализатор от блока.
func cIsInitializerBrace(buf []cToken) bool {
	if len(buf) == 0 {
		return false
	}
	last := buf[len(buf)-1]
	if last.Kind == cTokPunct && (last.Text == "=" || last.Text == ",") {
		return true
	}
	if last.Kind == cTokPunct && last.Text == ")" {
		first := buf[0]
		return !(first.Kind == cTokIdent && cBlockKeywords[first.Text])
	}
	return false
}

// cSplitStatements режет блок на простые утверждения, рекурсивно входя в блоки.
func cSplitStatements(toks []cToken) [][]cToken {
	var out [][]cToken
	var buf []cToken
	flush := func() {
		if len(buf) > 0 {
			out = append(out, buf)
			buf = nil
		}
	}
	for i := 0; i < len(toks); {
		t := toks[i]
		if t.Kind == cTokPunct && (t.Text == "(" || t.Text == "[") {
			j := cSkipGroup(toks, i)
			buf = append(buf, toks[i:j]...)
			i = j
			continue
		}
		if t.Kind == cTokPunct && t.Text == "{" {
			j := cMatch(toks, i, "{", "}")
			if j < 0 {
				buf = append(buf, t)
				i++
				continue
			}
			if cIsInitializerBrace(buf) {
				buf = append(buf, toks[i:j+1]...)
				i = j + 1
				continue
			}
			flush()
			out = append(out, cSplitStatements(toks[i+1:j])...)
			i = j + 1
			continue
		}
		if t.Kind == cTokPunct && t.Text == ";" {
			flush()
			i++
			continue
		}
		buf = append(buf, t)
		i++
	}
	flush()
	return out
}

// cDeclOf разбирает левую часть: объявление ("T name") либо присваивание.
func cDeclOf(lhs []cToken) (string, bool) {
	if len(lhs) == 0 || lhs[len(lhs)-1].Kind != cTokIdent {
		return "", false
	}
	name := lhs[len(lhs)-1].Text
	head := lhs[:len(lhs)-1]
	if len(head) == 0 {
		return name, false
	}
	hasIdent := false
	for _, t := range head {
		if t.Kind == cTokIdent {
			hasIdent = true
			continue
		}
		if t.Kind == cTokPunct && t.Text == "*" {
			continue
		}
		return "", false
	}
	if !hasIdent || head[0].Kind != cTokIdent {
		return "", false
	}
	return name, true
}

// cBaseOfLHS — базовая переменная для "r.data.p", "a->data", "a[i]".
func cBaseOfLHS(lhs []cToken) string {
	if len(lhs) == 0 || lhs[0].Kind != cTokIdent {
		return ""
	}
	if len(lhs) == 1 {
		return lhs[0].Text
	}
	if lhs[1].Kind == cTokPunct && (lhs[1].Text == "." || lhs[1].Text == "->" || lhs[1].Text == "[") {
		return lhs[0].Text
	}
	return ""
}

// cOwnedLocals — владеющие локальные переменные тела (фикспойнт).
// Владение распространяется и через запись в поле структуры
// (`sk_any r; r.data.p = a;`), а не только через `name = expr`.
func cOwnedLocals(toks []cToken, params []string, resolve cOwnershipResolver) map[string]bool {
	body := toks
	if len(body) > 0 && body[0].Kind == cTokPunct && body[0].Text == "{" &&
		cMatch(body, 0, "{", "}") == len(body)-1 {
		body = body[1 : len(body)-1]
	}

	type cAssignment struct {
		name string
		rhs  []cToken
	}
	locals := make(map[string]bool)
	var assigns []cAssignment

	for _, st := range cSplitStatements(body) {
		eq := cTopLevel(st, cIsAssign)
		if len(eq) == 0 {
			if name, isDecl := cDeclOf(st); isDecl {
				locals[name] = true
			}
			continue
		}
		k := eq[0]
		lhs, rhs := st[:k], st[k+1:]
		if name, isDecl := cDeclOf(lhs); isDecl {
			locals[name] = true
			assigns = append(assigns, cAssignment{name: name, rhs: rhs})
			continue
		}
		if base := cBaseOfLHS(lhs); base != "" {
			assigns = append(assigns, cAssignment{name: base, rhs: rhs})
		}
	}
	for _, p := range params {
		delete(locals, p)
	}

	owned := make(map[string]bool)
	for changed := true; changed; {
		changed = false
		for _, a := range assigns {
			if !locals[a.name] || owned[a.name] {
				continue
			}
			if cExprOwned(a.rhs, owned, resolve) {
				owned[a.name] = true
				changed = true
			}
		}
	}
	return owned
}

func cAnalyzeTokensOwnership(toks []cToken, params []string, resolve cOwnershipResolver) bool {
	owned := cOwnedLocals(toks, params, resolve)
	for _, expr := range cReturnExprs(toks) {
		if cExprOwned(expr, owned, resolve) {
			return true
		}
	}
	return false
}

func cAnalyzeBodyOwnership(body string, params []string, resolve cOwnershipResolver) bool {
	return cAnalyzeTokensOwnership(cLex(body), params, resolve)
}

// containsAllocator — выделяет ли выражение память само по себе.
func containsAllocator(expr string) bool {
	return cExprOwned(cLex(expr), nil, nil)
}
