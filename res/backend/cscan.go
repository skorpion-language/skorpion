package backend

import "strings"

// ============================================================================
// Лексер C для анализа владения.
//
// Комментарии, строки, символьные литералы и директивы препроцессора
// выделяются в токены на этапе лексинга, поэтому скобки внутри них физически
// не могут повлиять на баланс: '}' в `== '}'` больше не обрывает тело функции.
// ============================================================================

type cTokKind uint8

const (
	cTokIdent cTokKind = iota
	cTokNumber
	cTokLiteral
	cTokPunct
)

type cToken struct {
	Kind  cTokKind
	Text  string
	Start int
	End   int
}

var cOps3 = []string{"<<=", ">>=", "..."}

var cOps2 = []string{
	"->", "++", "--", "==", "!=", "<=", ">=", "&&", "||",
	"<<", ">>", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=",
}

// cControlKeywords — после них '(' не является заголовком функции.
var cControlKeywords = map[string]bool{
	"if": true, "while": true, "for": true, "switch": true, "return": true,
	"sizeof": true, "case": true, "default": true, "do": true, "else": true,
}

// cBlockKeywords — после них '{' открывает блок, а не инициализатор.
var cBlockKeywords = map[string]bool{
	"if": true, "else": true, "while": true, "for": true,
	"switch": true, "do": true, "try": true, "catch": true,
}

func cIsIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func cIsDigit(c byte) bool { return c >= '0' && c <= '9' }

func cOperatorAt(src string, i int) string {
	for _, op := range cOps3 {
		if strings.HasPrefix(src[i:], op) {
			return op
		}
	}
	for _, op := range cOps2 {
		if strings.HasPrefix(src[i:], op) {
			return op
		}
	}
	return ""
}

// cSkipPreproc пропускает директиву препроцессора с учётом переносов через '\'.
func cSkipPreproc(src string, i int) int {
	n := len(src)
	for j := i; j < n; j++ {
		if src[j] != '\n' {
			continue
		}
		k := j - 1
		for k >= 0 && (src[k] == ' ' || src[k] == '\t' || src[k] == '\r') {
			k--
		}
		if k >= 0 && src[k] == '\\' {
			continue
		}
		return j
	}
	return n
}

func cLex(src string) []cToken {
	var toks []cToken
	i, n := 0, len(src)
	for i < n {
		ch := src[i]

		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == '\v' || ch == '\f' {
			i++
			continue
		}
		if ch == '/' && i+1 < n && src[i+1] == '/' {
			if k := strings.IndexByte(src[i:], '\n'); k >= 0 {
				i += k
			} else {
				i = n
			}
			continue
		}
		if ch == '/' && i+1 < n && src[i+1] == '*' {
			if k := strings.Index(src[i+2:], "*/"); k >= 0 {
				i += 2 + k + 2
			} else {
				i = n
			}
			continue
		}
		if ch == '#' {
			i = cSkipPreproc(src, i)
			continue
		}
		if ch == '"' || ch == '\'' {
			j := i + 1
			for j < n {
				if src[j] == '\\' {
					j += 2
					continue
				}
				if src[j] == ch {
					j++
					break
				}
				if src[j] == '\n' {
					break
				}
				j++
			}
			if j > n {
				j = n
			}
			toks = append(toks, cToken{Kind: cTokLiteral, Text: src[i:j], Start: i, End: j})
			i = j
			continue
		}
		if cIsIdentStart(ch) {
			j := i + 1
			for j < n && isIdentChar(src[j]) {
				j++
			}
			toks = append(toks, cToken{Kind: cTokIdent, Text: src[i:j], Start: i, End: j})
			i = j
			continue
		}
		if cIsDigit(ch) {
			j := i + 1
			for j < n && (isIdentChar(src[j]) || src[j] == '.') {
				j++
			}
			toks = append(toks, cToken{Kind: cTokNumber, Text: src[i:j], Start: i, End: j})
			i = j
			continue
		}
		if op := cOperatorAt(src, i); op != "" {
			toks = append(toks, cToken{Kind: cTokPunct, Text: op, Start: i, End: i + len(op)})
			i += len(op)
			continue
		}
		toks = append(toks, cToken{Kind: cTokPunct, Text: src[i : i+1], Start: i, End: i + 1})
		i++
	}
	return toks
}

func cCloseFor(open string) string {
	switch open {
	case "(":
		return ")"
	case "[":
		return "]"
	case "{":
		return "}"
	}
	return ""
}

// cMatch возвращает индекс парного закрывающего токена или -1.
func cMatch(toks []cToken, open int, openCh, closeCh string) int {
	depth := 0
	for k := open; k < len(toks); k++ {
		t := toks[k]
		if t.Kind != cTokPunct {
			continue
		}
		if t.Text == openCh {
			depth++
		} else if t.Text == closeCh {
			depth--
			if depth == 0 {
				return k
			}
		}
	}
	return -1
}

// cSkipGroup возвращает индекс за пределами парной группы.
func cSkipGroup(toks []cToken, i int) int {
	j := cMatch(toks, i, toks[i].Text, cCloseFor(toks[i].Text))
	if j < 0 {
		return len(toks)
	}
	return j + 1
}

func cIsGroupOpen(t cToken) bool {
	return t.Kind == cTokPunct && (t.Text == "(" || t.Text == "[" || t.Text == "{")
}

// cTopLevel — индексы токенов верхнего уровня, удовлетворяющих pred.
func cTopLevel(toks []cToken, pred func([]cToken, int) bool) []int {
	var res []int
	for i := 0; i < len(toks); {
		if cIsGroupOpen(toks[i]) {
			i = cSkipGroup(toks, i)
			continue
		}
		if pred(toks, i) {
			res = append(res, i)
		}
		i++
	}
	return res
}

// cSplitTop режет по разделителю верхнего уровня. Всегда >= 1 часть.
func cSplitTop(toks []cToken, sep string) [][]cToken {
	var parts [][]cToken
	start := 0
	for i := 0; i < len(toks); {
		t := toks[i]
		if cIsGroupOpen(t) {
			i = cSkipGroup(toks, i)
			continue
		}
		if t.Kind == cTokPunct && t.Text == sep {
			parts = append(parts, toks[start:i])
			i++
			start = i
			continue
		}
		i++
	}
	return append(parts, toks[start:])
}

func cStripParens(toks []cToken) []cToken {
	for len(toks) >= 2 &&
		toks[0].Kind == cTokPunct && toks[0].Text == "(" &&
		cMatch(toks, 0, "(", ")") == len(toks)-1 {
		toks = toks[1 : len(toks)-1]
	}
	return toks
}

func cLooksLikeType(toks []cToken) bool {
	if len(toks) == 0 || toks[0].Kind != cTokIdent {
		return false
	}
	for _, t := range toks {
		if t.Kind == cTokIdent {
			continue
		}
		if t.Kind == cTokPunct && t.Text == "*" {
			continue
		}
		return false
	}
	return true
}

func cIsAssign(toks []cToken, k int) bool {
	return toks[k].Kind == cTokPunct && toks[k].Text == "="
}

func isPlainCIdent(s string) bool {
	if s == "" || !cIsIdentStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isIdentChar(s[i]) {
			return false
		}
	}
	return true
}

func isPlainIdent(s string) bool { return isPlainCIdent(s) }

// ============================================================================
// Извлечение функций
// ============================================================================

type cFunction struct {
	Name       string
	ReturnType string
	Params     []string
	Body       string
	Tokens     []cToken // токены тела, включая внешние фигурные скобки
}

// cParamNames — последний идентификатор верхнего уровня перед ',' или ')'.
func cParamNames(toks []cToken) []string {
	var params []string
	depth := 0
	last := ""
	for _, t := range toks {
		if t.Kind == cTokPunct {
			switch t.Text {
			case "(", "[":
				depth++
			case ")", "]":
				depth--
			case ",":
				if depth == 0 {
					if last != "" && last != "void" {
						params = append(params, last)
					}
					last = ""
				}
			}
			continue
		}
		if t.Kind == cTokIdent && depth == 0 {
			last = t.Text
		}
	}
	if last != "" && last != "void" {
		params = append(params, last)
	}
	return params
}

// extractCFunctions находит определения функций на уровне файла.
// Прототипы (после ')' идёт ';') не попадают; тела перепрыгиваются целиком,
// поэтому вложенные управляющие конструкции не мешают.
func extractCFunctions(code string) []cFunction {
	toks := cLex(code)
	var out []cFunction
	i, stmt := 0, 0
	for i < len(toks) {
		t := toks[i]

		if t.Kind == cTokPunct && t.Text == "{" {
			i = cSkipGroup(toks, i)
			stmt = i
			continue
		}
		if t.Kind == cTokPunct && t.Text == ";" {
			i++
			stmt = i
			continue
		}
		if t.Kind != cTokPunct || t.Text != "(" {
			i++
			continue
		}

		j := cMatch(toks, i, "(", ")")
		if j < 0 {
			i++
			continue
		}
		if j+1 >= len(toks) || toks[j+1].Kind != cTokPunct || toks[j+1].Text != "{" ||
			i-1 <= stmt || toks[i-1].Kind != cTokIdent || cControlKeywords[toks[i-1].Text] {
			i = j + 1
			continue
		}

		nameIdx := i - 1
		retToks := toks[stmt:nameIdx]
		if len(retToks) == 0 {
			i = j + 1
			continue
		}
		bad := false
		var retParts []string
		for _, rt := range retToks {
			if rt.Kind == cTokPunct && rt.Text != "*" {
				bad = true
				break
			}
			retParts = append(retParts, rt.Text)
		}
		if bad {
			i = j + 1
			continue
		}

		bodyEnd := cMatch(toks, j+1, "{", "}")
		if bodyEnd < 0 {
			i = j + 1
			continue
		}
		bodyToks := toks[j+1 : bodyEnd+1]
		out = append(out, cFunction{
			Name:       toks[nameIdx].Text,
			ReturnType: strings.Join(retParts, " "),
			Params:     cParamNames(toks[i+1 : j]),
			Body:       code[bodyToks[0].Start:bodyToks[len(bodyToks)-1].End],
			Tokens:     bodyToks,
		})
		i = bodyEnd + 1
		stmt = i
	}
	return out
}

// cReturnExprs — выражения всех return в произвольном блоке токенов.
func cReturnExprs(toks []cToken) [][]cToken {
	var out [][]cToken
	for i := 0; i < len(toks); i++ {
		if toks[i].Kind != cTokIdent || toks[i].Text != "return" {
			continue
		}
		j := i + 1
		for j < len(toks) && !(toks[j].Kind == cTokPunct && toks[j].Text == ";") {
			j++
		}
		if j > i+1 {
			out = append(out, toks[i+1:j])
		}
		i = j
	}
	return out
}

// extractCReturns — совместимая обёртка: текст выражений return.
func extractCReturns(body string) []string {
	var out []string
	for _, expr := range cReturnExprs(cLex(body)) {
		if len(expr) == 0 {
			continue
		}
		out = append(out, strings.TrimSpace(body[expr[0].Start:expr[len(expr)-1].End]))
	}
	return out
}

// findMatchingBrace — совместимая обёртка поверх лексера (байтовые смещения).
func findMatchingBrace(code string, start int) (int, bool) {
	if start < 0 || start >= len(code) || code[start] != '{' {
		return 0, false
	}
	toks := cLex(code)
	for i, t := range toks {
		if t.Start != start || t.Kind != cTokPunct || t.Text != "{" {
			continue
		}
		j := cMatch(toks, i, "{", "}")
		if j < 0 {
			return 0, false
		}
		return toks[j].Start, true
	}
	return 0, false
}

// isCHeapType — возвращает ли C-функция значение, которым надо владеть.
// Голые указатели на sk-контейнеры и не-const char* тоже считаются heap.
func isCHeapType(cType string) bool {
	var base []string
	stars, isConst := 0, false
	for _, t := range cLex(cType) {
		if t.Kind == cTokPunct && t.Text == "*" {
			stars++
			continue
		}
		if t.Kind != cTokIdent {
			continue
		}
		switch t.Text {
		case "static", "inline", "extern", "register", "volatile",
			"struct", "union", "enum", "_Thread_local":
		case "const":
			isConst = true
		default:
			base = append(base, t.Text)
		}
	}
	if len(base) != 1 {
		return false
	}
	switch base[0] {
	case "sk_any", "sk_string", "sk_arr", "sk_dict_ref":
		return stars == 0
	case "sk_array", "sk_dict":
		return stars == 1
	case "char":
		return stars == 1 && !isConst
	}
	return false
}
