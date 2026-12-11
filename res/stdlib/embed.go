package stdlib

import _ "embed"

//go:embed io.sk
var IO_SK string

//go:embed ref.sk
var REF_SK string

//go:embed os.sk
var OS_SK string

//go:embed strings.sk
var STRINGS_SK string

//go:embed math.sk
var MATH_SK string

//go:embed arrays.sk
var ARRAYS_SK string

//go:embed files.sk
var FILES_SK string

//go:embed json.sk
var JSON_SK string

//go:embed terminal.sk
var TERMINAL_SK string

//go:embed number.sk
var NUMBER_SK string

//go:embed network.sk
var NETWORK_SK string

var StdLib = map[string]string{
	"std/io":       IO_SK,
	"std/os":       OS_SK,
	"std/ref":      REF_SK,
	"std/strings":  STRINGS_SK,
	"std/files":    FILES_SK,
	"std/json":     JSON_SK,
	"std/math":     MATH_SK,
	"std/arrays":   ARRAYS_SK,
	"std/terminal": TERMINAL_SK,
	"std/number":   NUMBER_SK,
	"std/network":  NETWORK_SK,
}

func GetModule(path string) (string, bool) {
	content, ok := StdLib[path]
	return content, ok
}

func HasModule(path string) bool {
	_, ok := StdLib[path]
	return ok
}
