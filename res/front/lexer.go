package front

import (
	"fmt"
	"skrp/res/errors"
	"strings"
	"unicode"
)

type TokenType int

const (
	TOKEN_EOF TokenType = iota
	TOKEN_IDENT
	TOKEN_NUMBER
	TOKEN_STRING
	TOKEN_KEYWORD
	TOKEN_PLUSPLUS
	TOKEN_MINUSMINUS
	// Символы
	TOKEN_LPAREN
	TOKEN_RPAREN
	TOKEN_LBRACE
	TOKEN_RBRACE
	TOKEN_LBRACKET
	TOKEN_RBRACKET
	TOKEN_SEMICOLON
	TOKEN_COMMA
	TOKEN_NEQ
	TOKEN_EQEQ
	TOKEN_PLUSEQ    // +=
	TOKEN_MINUSEQ   // -=
	TOKEN_STAREQ    // *=
	TOKEN_SLASHEQ   // /=
	TOKEN_PERCENTEQ // %=
	TOKEN_POWEQ     // **=
	TOKEN_LTE
	TOKEN_GTE
	TOKEN_PLUS
	TOKEN_MINUS
	TOKEN_STAR
	TOKEN_SLASH
	TOKEN_CARET
	TOKEN_POW
	TOKEN_UNICODE_LIT
	TOKEN_EQUALS
	TOKEN_LT
	TOKEN_GT
	TOKEN_NOT
	TOKEN_AND
	TOKEN_OR
	TOKEN_AMPERSAND
	TOKEN_HASH
	TOKEN_DOLLAR
	TOKEN_DOT
	TOKEN_DOTDOT
	TOKEN_QUESTION
	TOKEN_CHARLIT
	TOKEN_COLON
	TOKEN_INCLUDE_C
	TOKEN_AT
	TOKEN_PERCENT
	TOKEN_BACKTICK
	TOKEN_TILDE
	TOKEN_VERSION // @1.0.0
	TOKEN_ELLIPSIS
	TOKEN_SHL      // <<
	TOKEN_SHR      // >>
	TOKEN_BIT_AND  // AND
	TOKEN_BIT_OR   // OR
	TOKEN_BIT_XOR  // XOR
	TOKEN_BIT_NOT  // NOT
	TOKEN_BIT_NAND // NAND
)

type Token struct {
	Type    TokenType
	Literal string
	Line    int
	Column  int
}

type Lexer struct {
	input       string
	pos         int
	line        int
	col         int
	peekPos     int
	LastComment string
}

func NewLexer(input string) *Lexer {
	return &Lexer{
		input:   input,
		pos:     0,
		line:    1,
		col:     1,
		peekPos: 0,
	}
}

func (l *Lexer) Snapshot() (int, int, int, string) {
	return l.pos, l.line, l.col, l.LastComment
}

func (l *Lexer) Restore(pos, line, col int, lastComment string) {
	l.pos = pos
	l.line = line
	l.col = col
	l.LastComment = lastComment
}

func (l *Lexer) NextToken() Token {
	l.skipWhitespace()
	if l.pos >= len(l.input) {
		return Token{Type: TOKEN_EOF, Literal: "", Line: l.line, Column: l.col}
	}

	ch := l.input[l.pos]

	if ch == '/' && l.peek() == '*' {
		l.LastComment = ""
		return l.readMultilineComment()
	}

	if ch == '/' && l.peek() == '/' {
		start := l.pos
		l.readSingleLineComment()
		l.LastComment = strings.TrimSpace(l.input[start:l.pos])
		return l.NextToken()
	}

	if ch == '~' {
		return l.readTildes()
	}

	if unicode.IsDigit(rune(ch)) || (ch == '-' && l.pos+1 < len(l.input) && unicode.IsDigit(rune(l.input[l.pos+1]))) {
		return l.readNumber()
	}

	if ch == '\'' {
		return l.readCharLit()
	}

	if ch == '"' {
		// Проверка на """
		if l.pos+2 < len(l.input) &&
			l.input[l.pos+1] == '"' &&
			l.input[l.pos+2] == '"' {
			return l.readMultilineString()
		}
		return l.readString()
	}

	if ch == 'U' && l.pos+7 <= len(l.input) && l.input[l.pos:l.pos+7] == "Unicode" {
		next := l.input[l.pos+7]
		if next == '[' {
			return l.readUnicodeLit()
		}
	}

	if unicode.IsLetter(rune(ch)) || ch == '_' {
		return l.readIdent()
	}

	switch ch {
	case '(':
		return l.makeToken(TOKEN_LPAREN, "(")
	case ')':
		return l.makeToken(TOKEN_RPAREN, ")")
	case '{':
		return l.makeToken(TOKEN_LBRACE, "{")
	case '}':
		return l.makeToken(TOKEN_RBRACE, "}")
	case '[':
		return l.makeToken(TOKEN_LBRACKET, "[")
	case ']':
		return l.makeToken(TOKEN_RBRACKET, "]")
	case ';':
		return l.makeToken(TOKEN_SEMICOLON, ";")
	case ',':
		return l.makeToken(TOKEN_COMMA, ",")
	case '+':
		if l.peek() == '=' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_PLUSEQ, Literal: "+=", Line: l.line, Column: col}
		}
		if l.peek() == '+' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_PLUSPLUS, Literal: "++", Line: l.line, Column: col}
		}
		return l.makeToken(TOKEN_PLUS, "+")
	case '-':
		if l.peek() == '=' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_MINUSEQ, Literal: "-=", Line: l.line, Column: col}
		}
		if l.peek() == '-' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_MINUSMINUS, Literal: "--", Line: l.line, Column: col}
		}
		return l.makeToken(TOKEN_MINUS, "-")
	case '^':
		return l.makeToken(TOKEN_CARET, "^")
	case '*':
		if l.peek() == '*' {
			col := l.col
			// ** или **=
			if l.pos+2 < len(l.input) && l.input[l.pos+2] == '=' {
				l.pos += 3
				l.col += 3
				return Token{Type: TOKEN_POWEQ, Literal: "**=", Line: l.line, Column: col}
			}
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_POW, Literal: "**", Line: l.line, Column: col}
		}
		if l.peek() == '=' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_STAREQ, Literal: "*=", Line: l.line, Column: col}
		}
		return l.makeToken(TOKEN_STAR, "*")
	case '/':
		if l.peek() == '=' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_SLASHEQ, Literal: "/=", Line: l.line, Column: col}
		}
		return l.makeToken(TOKEN_SLASH, "/")
	case '=':
		if l.peek() == '=' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_EQEQ, Literal: "==", Line: l.line, Column: col}
		}
		return l.makeToken(TOKEN_EQUALS, "=")
	case '!':
		if l.peek() == '=' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_NEQ, Literal: "!=", Line: l.line, Column: col}
		}
		return l.makeToken(TOKEN_NOT, "!")
	case '<':
		if l.peek() == '<' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_SHL, Literal: "<<", Line: l.line, Column: col}
		}
		if l.peek() == '=' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_LTE, Literal: "<=", Line: l.line, Column: col}
		}
		return l.makeToken(TOKEN_LT, "<")
	case '>':
		if l.peek() == '>' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_SHR, Literal: ">>", Line: l.line, Column: col}
		}
		if l.peek() == '=' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_GTE, Literal: ">=", Line: l.line, Column: col}
		}
		return l.makeToken(TOKEN_GT, ">")
	case '?':
		return l.makeToken(TOKEN_QUESTION, "?")
	case ':':
		return l.makeToken(TOKEN_COLON, ":")
	case '&':
		if l.peek() == '&' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_AND, Literal: "&&", Line: l.line, Column: col}
		}
		return l.makeToken(TOKEN_AMPERSAND, "&")
	case '|':
		if l.peek() == '|' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_OR, Literal: "||", Line: l.line, Column: col}
		}
		errors.NewError("0101", "Unknown character '|'", l.line, l.col, "")
		l.pos++
		l.col++
		return l.NextToken()
	case '%':
		if l.peek() == '=' {
			col := l.col
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_PERCENTEQ, Literal: "%=", Line: l.line, Column: col}
		}
		return l.makeToken(TOKEN_PERCENT, "%")
	case '#':
		return l.makeToken(TOKEN_HASH, "#")
	case '$':
		return l.makeToken(TOKEN_DOLLAR, "$")
	case '.':
		col := l.col
		// ... — три точки
		if l.pos+2 < len(l.input) && l.input[l.pos+1] == '.' && l.input[l.pos+2] == '.' {
			l.pos += 3
			l.col += 3
			return Token{Type: TOKEN_ELLIPSIS, Literal: "...", Line: l.line, Column: col}
		}
		// .. — две точки
		if l.peek() == '.' {
			l.pos += 2
			l.col += 2
			return Token{Type: TOKEN_DOTDOT, Literal: "..", Line: l.line, Column: col}
		}
		// . — одна точка
		return l.makeToken(TOKEN_DOT, ".")
	case '@':
		return l.readVersion()
	default:
		errors.NewError("0100", "Unknown character", l.line, l.col, "")
		l.pos++
		l.col++
		return l.NextToken()
	}
}

// readVersion читает @x.y.z (или @x.y, @x) как единый токен.
// Формат: '@' + цифры + ('.' + цифры)*
// Суффиксы вроде -dev.N игнорируются (читаются как отдельные токены,
// но для версий библиотек мы их не поддерживаем — только x.y.z).
func (l *Lexer) readVersion() Token {
	startCol := l.col
	start := l.pos

	l.pos++ // '@'
	l.col++

	// Должна быть хотя бы одна цифра
	if l.pos >= len(l.input) || !unicode.IsDigit(rune(l.input[l.pos])) {
		errors.NewError("0127", "Expected version number after '@'", l.line, l.col, "")
		return Token{Type: TOKEN_VERSION, Literal: "@", Line: l.line, Column: startCol}
	}

	// Читаем цифры и точки
	for l.pos < len(l.input) {
		ch := l.input[l.pos]
		if unicode.IsDigit(rune(ch)) {
			l.pos++
			l.col++
			continue
		}
		if ch == '.' {
			// Точка допустима только если после неё цифра
			if l.pos+1 < len(l.input) && unicode.IsDigit(rune(l.input[l.pos+1])) {
				l.pos++
				l.col++
				continue
			}
			break
		}
		break
	}

	literal := l.input[start:l.pos]
	return Token{Type: TOKEN_VERSION, Literal: literal, Line: l.line, Column: startCol}
}

func (l *Lexer) makeToken(tt TokenType, lit string) Token {
	tok := Token{Type: tt, Literal: lit, Line: l.line, Column: l.col}
	l.pos++
	l.col++
	return tok
}

func (l *Lexer) readUnicodeLit() Token {
	startCol := l.col
	l.pos += 7 // "Unicode"
	l.col += 7

	if l.pos >= len(l.input) || l.input[l.pos] != '[' {
		errors.NewError("0120", "Expected '[' after Unicode", l.line, l.col, "")
		return Token{Type: TOKEN_UNICODE_LIT, Literal: "", Line: l.line, Column: startCol}
	}
	l.pos++ // [
	l.col++

	if l.pos >= len(l.input) || l.input[l.pos] != '"' {
		errors.NewError("0121", "Expected '\"' in Unicode[...]", l.line, l.col, "")
		return Token{Type: TOKEN_UNICODE_LIT, Literal: "", Line: l.line, Column: startCol}
	}
	l.pos++ // "
	l.col++

	hexStart := l.pos
	for l.pos < len(l.input) && l.input[l.pos] != '"' {
		l.pos++
		l.col++
	}

	if l.pos >= len(l.input) {
		errors.NewError("0122", "Unterminated Unicode string", l.line, l.col, "")
		return Token{Type: TOKEN_UNICODE_LIT, Literal: "", Line: l.line, Column: startCol}
	}

	hex := l.input[hexStart:l.pos]
	l.pos++ // "
	l.col++

	if l.pos >= len(l.input) || l.input[l.pos] != ']' {
		errors.NewError("0123", "Expected ']' after Unicode[...]", l.line, l.col, "")
		return Token{Type: TOKEN_UNICODE_LIT, Literal: hex, Line: l.line, Column: startCol}
	}
	l.pos++ // ]
	l.col++

	return Token{Type: TOKEN_UNICODE_LIT, Literal: hex, Line: l.line, Column: startCol}
}

func (l *Lexer) readIdent() Token {
	start := l.pos
	startCol := l.col
	for l.pos < len(l.input) && (unicode.IsLetter(rune(l.input[l.pos])) || unicode.IsDigit(rune(l.input[l.pos])) || l.input[l.pos] == '_') {
		l.pos++
		l.col++
	}
	literal := l.input[start:l.pos]
	tokType := TOKEN_IDENT
	keywords := map[string]TokenType{
		"use":      TOKEN_KEYWORD,
		"const":    TOKEN_KEYWORD,
		"func":     TOKEN_KEYWORD,
		"if":       TOKEN_KEYWORD,
		"elsif":    TOKEN_KEYWORD,
		"else":     TOKEN_KEYWORD,
		"case":     TOKEN_KEYWORD,
		"for":      TOKEN_KEYWORD,
		"in":       TOKEN_KEYWORD,
		"break":    TOKEN_KEYWORD,
		"continue": TOKEN_KEYWORD,
		"do":       TOKEN_KEYWORD,
		"while":    TOKEN_KEYWORD,
		"type":     TOKEN_KEYWORD,
		"return":   TOKEN_KEYWORD,
		"null":     TOKEN_KEYWORD,
		"void":     TOKEN_KEYWORD,
		"int":      TOKEN_KEYWORD,
		"uwee":     TOKEN_KEYWORD,
		"wee":      TOKEN_KEYWORD,
		"long":     TOKEN_KEYWORD,
		"char":     TOKEN_KEYWORD,
		"string":   TOKEN_KEYWORD,
		"async":    TOKEN_KEYWORD,
		"await":    TOKEN_KEYWORD,
		"notready": TOKEN_KEYWORD,
		"arr":      TOKEN_KEYWORD,
		"dict":     TOKEN_KEYWORD,
		"float":    TOKEN_KEYWORD,
		"double":   TOKEN_KEYWORD,
		"bool":     TOKEN_KEYWORD,
		"any":      TOKEN_KEYWORD,
		"true":     TOKEN_KEYWORD,
		"false":    TOKEN_KEYWORD,
		"defer":    TOKEN_KEYWORD,
		"T":        TOKEN_KEYWORD,
		"AND":      TOKEN_BIT_AND,
		"OR":       TOKEN_BIT_OR,
		"XOR":      TOKEN_BIT_XOR,
		"NOT":      TOKEN_BIT_NOT,
		"NAND":     TOKEN_BIT_NAND,
		"new":      TOKEN_KEYWORD,
		"inherit":  TOKEN_KEYWORD,
		"Error":    TOKEN_KEYWORD,
		"throw":    TOKEN_KEYWORD,
		"try":      TOKEN_KEYWORD,
		"catch":    TOKEN_KEYWORD,
		"as":       TOKEN_KEYWORD,
		"includeC": TOKEN_INCLUDE_C,
		"IknowIdo": TOKEN_KEYWORD,
	}
	if kwType, ok := keywords[literal]; ok {
		tokType = kwType
	}
	return Token{Type: tokType, Literal: literal, Line: l.line, Column: startCol}
}

func (l *Lexer) readCharLit() Token {
	startCol := l.col
	l.pos++ // '
	l.col++

	if l.pos >= len(l.input) {
		errors.NewError("0110", "Unterminated char literal", l.line, l.col, "")
		return Token{Type: TOKEN_CHARLIT, Literal: "", Line: l.line, Column: startCol}
	}

	var ch byte
	if l.input[l.pos] == '\\' && l.pos+1 < len(l.input) {
		l.pos++
		l.col++
		esc := l.input[l.pos]
		switch esc {
		case 'n':
			ch = '\n'
		case 't':
			ch = '\t'
		case 'r':
			ch = '\r'
		case '0':
			ch = 0
		case '\\':
			ch = '\\'
		case '\'':
			ch = '\''
		case '"':
			ch = '"'
		case 'a':
			ch = 0x07
		case 'b':
			ch = 0x08
		case 'f':
			ch = 0x0C
		case 'v':
			ch = 0x0B
		default:
			errors.NewWarning("0111", fmt.Sprintf("Unknown escape '\\%c'", esc), l.line, l.col, "")
			ch = esc
		}
		l.pos++
		l.col++
	} else {
		ch = l.input[l.pos]
		l.pos++
		l.col++
	}

	if l.pos >= len(l.input) || l.input[l.pos] != '\'' {
		errors.NewError("0112", "Expected closing '", l.line, l.col, "")
		return Token{Type: TOKEN_CHARLIT, Literal: string(ch), Line: l.line, Column: startCol}
	}
	l.pos++ // '
	l.col++

	return Token{Type: TOKEN_CHARLIT, Literal: string(ch), Line: l.line, Column: startCol}
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func (l *Lexer) readNumber() Token {
	start := l.pos
	startCol := l.col

	// Минус
	if l.input[l.pos] == '-' {
		l.pos++
		l.col++
	}

	// Префиксы 0x, 0b, 0o
	if l.pos+1 < len(l.input) && l.input[l.pos] == '0' {
		next := l.input[l.pos+1]
		if next == 'x' || next == 'X' {
			l.pos += 2
			l.col += 2
			for l.pos < len(l.input) && isHexDigit(l.input[l.pos]) {
				l.pos++
				l.col++
			}
			return Token{Type: TOKEN_NUMBER, Literal: l.input[start:l.pos], Line: l.line, Column: startCol}
		}
		if next == 'b' || next == 'B' {
			l.pos += 2
			l.col += 2
			for l.pos < len(l.input) && (l.input[l.pos] == '0' || l.input[l.pos] == '1') {
				l.pos++
				l.col++
			}
			return Token{Type: TOKEN_NUMBER, Literal: l.input[start:l.pos], Line: l.line, Column: startCol}
		}
		if next == 'o' || next == 'O' {
			l.pos += 2
			l.col += 2
			for l.pos < len(l.input) && l.input[l.pos] >= '0' && l.input[l.pos] <= '7' {
				l.pos++
				l.col++
			}
			return Token{Type: TOKEN_NUMBER, Literal: l.input[start:l.pos], Line: l.line, Column: startCol}
		}
	}

	for l.pos < len(l.input) && unicode.IsDigit(rune(l.input[l.pos])) {
		l.pos++
		l.col++
	}
	if l.pos+1 < len(l.input) && l.input[l.pos] == '.' && unicode.IsDigit(rune(l.input[l.pos+1])) {
		l.pos++
		l.col++
		for l.pos < len(l.input) && unicode.IsDigit(rune(l.input[l.pos])) {
			l.pos++
			l.col++
		}
	}
	// Суффикс f/F — float
	if l.pos < len(l.input) && (l.input[l.pos] == 'f' || l.input[l.pos] == 'F') {
		l.pos++
		l.col++
	}
	// Суффикс u/U — uwee (uint8)
	if l.pos < len(l.input) && (l.input[l.pos] == 'u' || l.input[l.pos] == 'U') {
		l.pos++
		l.col++
	}
	// Суффикс w/W — wee (int8)
	if l.pos < len(l.input) && (l.input[l.pos] == 'w' || l.input[l.pos] == 'W') {
		l.pos++
		l.col++
	}
	// Суффикс l/L — long (int64)
	if l.pos < len(l.input) && (l.input[l.pos] == 'l' || l.input[l.pos] == 'L') {
		l.pos++
		l.col++
	}
	literal := l.input[start:l.pos]
	return Token{Type: TOKEN_NUMBER, Literal: literal, Line: l.line, Column: startCol}
}

func (l *Lexer) readString() Token {
	startCol := l.col
	l.pos++ // пропустить "
	l.col++
	var result strings.Builder

	for l.pos < len(l.input) && l.input[l.pos] != '"' {
		if l.input[l.pos] == '\\' && l.pos+1 < len(l.input) {
			l.pos++ // пропустить '\'
			l.col++
			esc := l.input[l.pos]
			switch esc {
			case 'n':
				result.WriteByte('\n')
			case 't':
				result.WriteByte('\t')
			case 'r':
				result.WriteByte('\r')
			case '0':
				result.WriteByte(0)
			case '\\':
				result.WriteByte('\\')
			case '"':
				result.WriteByte('"')
			case '\'':
				result.WriteByte('\'')
			case 'a':
				result.WriteByte(0x07) // bell
			case 'b':
				result.WriteByte(0x08) // backspace
			case 'f':
				result.WriteByte(0x0C) // form feed
			case 'v':
				result.WriteByte(0x0B) // vertical tab
			default:
				// Неизвестный escape — сохраняем как есть, но предупреждаем
				errors.NewWarning("0105",
					fmt.Sprintf("Unknown escape sequence '\\%c'", esc),
					l.line, l.col, "")
				result.WriteByte('\\')
				result.WriteByte(esc)
			}
			l.pos++
			l.col++
		} else {
			result.WriteByte(l.input[l.pos])
			l.pos++
			l.col++
		}
	}

	if l.pos >= len(l.input) {
		errors.NewError("0102", "Unterminated string", l.line, l.col, "")
		return Token{Type: TOKEN_STRING, Literal: "", Line: l.line, Column: startCol}
	}

	l.pos++ // пропустить "
	l.col++
	return Token{Type: TOKEN_STRING, Literal: result.String(), Line: l.line, Column: startCol}
}

func (l *Lexer) readMultilineString() Token {
	startCol := l.col
	l.pos += 3 // """
	l.col += 3

	var result strings.Builder

	for l.pos < len(l.input) {
		// Конец: """
		if l.pos+2 < len(l.input) &&
			l.input[l.pos] == '"' &&
			l.input[l.pos+1] == '"' &&
			l.input[l.pos+2] == '"' {
			l.pos += 3
			l.col += 3
			return Token{
				Type:    TOKEN_STRING,
				Literal: result.String(),
				Line:    l.line,
				Column:  startCol,
			}
		}

		// Экранирование: \"""
		if l.input[l.pos] == '\\' && l.pos+3 < len(l.input) &&
			l.input[l.pos+1] == '"' &&
			l.input[l.pos+2] == '"' &&
			l.input[l.pos+3] == '"' {
			l.pos += 4
			l.col += 4
			result.WriteString(`"""`)
			continue
		}

		// Обычные escape (\n, \t, ...) — как в readString
		if l.input[l.pos] == '\\' && l.pos+1 < len(l.input) {
			esc := l.input[l.pos+1]
			switch esc {
			case 'n':
				result.WriteByte('\n')
			case 't':
				result.WriteByte('\t')
			case 'r':
				result.WriteByte('\r')
			case '0':
				result.WriteByte(0)
			case '\\':
				result.WriteByte('\\')
			case '"':
				result.WriteByte('"')
			case '\'':
				result.WriteByte('\'')
			case 'a':
				result.WriteByte(0x07)
			case 'b':
				result.WriteByte(0x08)
			case 'f':
				result.WriteByte(0x0C)
			case 'v':
				result.WriteByte(0x0B)
			default:
				errors.NewWarning("0105",
					fmt.Sprintf("Unknown escape sequence '\\%c'", esc),
					l.line, l.col, "")
				result.WriteByte('\\')
				result.WriteByte(esc)
			}
			l.pos += 2
			l.col += 2
			continue
		}

		// Обычный символ
		if l.input[l.pos] == '\n' {
			result.WriteByte('\n')
			l.pos++
			l.line++
			l.col = 1
		} else {
			result.WriteByte(l.input[l.pos])
			l.pos++
			l.col++
		}
	}

	errors.NewError("0102", "Unterminated multiline string", l.line, l.col, "")
	return Token{
		Type:    TOKEN_STRING,
		Literal: result.String(),
		Line:    l.line,
		Column:  startCol,
	}
}

func (l *Lexer) readSingleLineComment() {
	for l.pos < len(l.input) && l.input[l.pos] != '\n' {
		l.pos++
	}
}

func (l *Lexer) readMultilineComment() Token {
	l.pos += 2
	l.col += 2
	for l.pos < len(l.input)-1 && !(l.input[l.pos] == '*' && l.input[l.pos+1] == '/') {
		if l.input[l.pos] == '\n' {
			l.line++
			l.col = 1
		} else {
			l.col++
		}
		l.pos++
	}
	if l.pos >= len(l.input)-1 {
		errors.NewError("0104", "Unterminated multi-line comment", l.line, l.col, "")
		return Token{Type: TOKEN_EOF, Literal: "", Line: l.line, Column: l.col}
	}
	l.pos += 2
	l.col += 2
	return l.NextToken()
}

func (l *Lexer) readTildes() Token {
	startCol := l.col
	l.pos++ // первая ~
	l.col++

	if l.pos < len(l.input) && l.input[l.pos] == '~' {
		l.pos++
		l.col++
	}
	if l.pos < len(l.input) && l.input[l.pos] == '~' {
		l.pos++
		l.col++
	}

	var code strings.Builder
	for l.pos < len(l.input) {
		if l.pos+2 < len(l.input) && l.input[l.pos] == '~' && l.input[l.pos+1] == '~' && l.input[l.pos+2] == '~' {
			l.pos += 3
			l.col += 3
			return Token{
				Type:    TOKEN_TILDE,
				Literal: strings.TrimSpace(code.String()),
				Line:    l.line,
				Column:  startCol,
			}
		}
		if l.input[l.pos] == '\n' {
			l.line++
			l.col = 1
		} else {
			l.col++
		}
		code.WriteByte(l.input[l.pos])
		l.pos++
	}

	errors.NewError("0103", "Unterminated tildes (~~~)", l.line, l.col, "")
	return Token{Type: TOKEN_TILDE, Literal: "", Line: l.line, Column: startCol}
}

func (l *Lexer) skipWhitespace() {
	newlines := 0
	for l.pos < len(l.input) {
		ch := l.input[l.pos]
		if ch == ' ' || ch == '\t' || ch == '\r' {
			l.pos++
			l.col++
		} else if ch == '\n' {
			l.pos++
			l.line++
			l.col = 1
			newlines++
		} else {
			break
		}
	}
	if newlines >= 2 {
		l.LastComment = ""
	}
}

func (l *Lexer) peek() byte {
	if l.pos+1 < len(l.input) {
		return l.input[l.pos+1]
	}
	return 0
}

func (tt TokenType) String() string {
	switch tt {
	case TOKEN_EOF:
		return "EOF"
	case TOKEN_IDENT:
		return "IDENT"
	case TOKEN_NUMBER:
		return "NUMBER"
	case TOKEN_STRING:
		return "STRING"
	case TOKEN_CHARLIT:
		return "CHARLIT"
	case TOKEN_KEYWORD:
		return "KEYWORD"
	case TOKEN_LPAREN:
		return "("
	case TOKEN_RPAREN:
		return ")"
	case TOKEN_LBRACE:
		return "{"
	case TOKEN_RBRACE:
		return "}"
	case TOKEN_LBRACKET:
		return "["
	case TOKEN_RBRACKET:
		return "]"
	case TOKEN_SEMICOLON:
		return ";"
	case TOKEN_COMMA:
		return ","
	case TOKEN_PLUS:
		return "+"
	case TOKEN_MINUS:
		return "-"
	case TOKEN_STAR:
		return "*"
	case TOKEN_SLASH:
		return "/"
	case TOKEN_POW:
		return "**"
	case TOKEN_EQUALS:
		return "="
	case TOKEN_LT:
		return "<"
	case TOKEN_GT:
		return ">"
	case TOKEN_NOT:
		return "!"
	case TOKEN_AMPERSAND:
		return "&"
	case TOKEN_HASH:
		return "#"
	case TOKEN_TILDE:
		return "~~~"
	case TOKEN_DOLLAR:
		return "$"
	case TOKEN_NEQ:
		return "!="
	case TOKEN_EQEQ:
		return "=="
	case TOKEN_LTE:
		return "<="
	case TOKEN_GTE:
		return ">="
	case TOKEN_DOT:
		return "."
	case TOKEN_DOTDOT:
		return ".."
	case TOKEN_AND:
		return "&&"
	case TOKEN_OR:
		return "||"
	case TOKEN_QUESTION:
		return "?"
	case TOKEN_CARET:
		return "^"
	case TOKEN_COLON:
		return ":"
	case TOKEN_PERCENT:
		return "%"
	case TOKEN_INCLUDE_C:
		return "includeC"
	case TOKEN_UNICODE_LIT:
		return "UNICODE"
	case TOKEN_VERSION:
		return "VERSION"
	case TOKEN_ELLIPSIS:
		return "..."
	case TOKEN_PLUSPLUS:
		return "++"
	case TOKEN_MINUSMINUS:
		return "--"
	case TOKEN_PLUSEQ:
		return "+="
	case TOKEN_MINUSEQ:
		return "-="
	case TOKEN_STAREQ:
		return "*="
	case TOKEN_SLASHEQ:
		return "/="
	case TOKEN_PERCENTEQ:
		return "%="
	case TOKEN_POWEQ:
		return "**="
	default:
		return "UNKNOWN"
	}
}
