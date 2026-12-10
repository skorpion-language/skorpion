// Package naming — централизованное построение имён переменных, файлов, путей.
//
// Все правила именования в Skorpion собраны здесь. Если нужно изменить формат
// (например, добавить namespace prefix или изменить разделитель), меняем только в этом пакете.
package utils

import (
	"crypto/sha256"
	"fmt"
	"path"
	"strings"
)

// ============================================================================
// Переменные и функции
// ============================================================================

// GlobalVarName строит уникальное имя для импортированной глобальной переменной.
// Формат: <moduleName>_<varName>
// Пример: math_PI, io_stdout
func GlobalVarName(moduleName, varName string) string {
	return moduleName + "_" + varName
}

// GlobalVarAlias строит ключ для карты алиасов: <alias>.<varName>
// Пример: m.PI → "m.PI"
func GlobalVarAlias(alias, varName string) string {
	return alias + "." + varName
}

// cFuncPrefix — префикс C-функций, порождённых из Skorpion-кода.
// Меняется ТОЛЬКО здесь: и определение, и вызов идут через CFunctionName.
const cFuncPrefix = "__sk__"

// CFunctionName строит имя C-функции из Skorpion-имени.
//
//	main            → main         (точка входа C)
//	__sk__get_config→ __sk__get_config (уже C-имя, не трогаем)
//	sk_int_add      → sk_int_add   (runtime из writeRuntime/IncludeC)
//	any_to_string   → any_to_string(runtime)
//	println         → __sk__println
func CFunctionName(skName string) string {
	if skName == "main" {
		return "main"
	}
	if strings.HasPrefix(skName, cFuncPrefix) ||
		strings.HasPrefix(skName, "sk_") ||
		strings.HasPrefix(skName, "any_") {
		return skName
	}
	return cFuncPrefix + skName
}

// CFunctionPrefix — для мест, которым нужно знать префикс (codegen, отладка).
func CFunctionPrefix() string { return cFuncPrefix }

// TempVarName строит уникальное имя временной переменной.
// Возвращает хеш от funcName.counter для гарантии уникальности.
func TempVarName(funcName string, counter int) string {
	name := fmt.Sprintf("t%d", counter)
	uniqueName := name
	if funcName != "" {
		uniqueName = funcName + "." + name
	}
	h := sha256.Sum256([]byte(uniqueName))
	return "v_" + fmt.Sprintf("%x", h[:8])
}

// CFunctionNameHashed — уникальное C-имя Sk-функции по модулю и имени.
// main → main. Runtime/C-хелперы сюда НЕ попадают (для них CFunctionName).
func CFunctionNameHashed(module, name string) string {
	if name == "main" {
		return "main"
	}
	key := name
	if module != "" {
		key = module + "." + name
	}
	h := sha256.Sum256([]byte(key))
	return "fn_" + fmt.Sprintf("%x", h[:8])
}

// ============================================================================
// Файлы библиотек и пакетов
// ============================================================================

// LibraryFileName строит имя файла .sklib.
// Формат: LIBRARY-<name>-<version>.sklib
func LibraryFileName(name, version string) string {
	return fmt.Sprintf("LIBRARY-%s-%s.sklib", name, version)
}

// PackageFileName строит имя файла .skpkg.
// Формат: <name>-<version>.skpkg
func PackageFileName(name, version string) string {
	return fmt.Sprintf("%s-%s.skpkg", name, version)
}

// ============================================================================
// Пути установки
// ============================================================================

// LibraryInstallPath строит относительный путь установки .sklib внутри libs/.
// Формат: <author>/<name>/<fileName>
func LibraryInstallPath(author, name, fileName string) string {
	return path.Join(author, name, fileName)
}

// LibraryDir строит путь к директории библиотеки внутри libs/.
// Формат: <author>/<name>
func LibraryDir(author, name string) string {
	return path.Join(author, name)
}

// IncludeBlobPath строит путь к blob-файлу внутри .skpkg архива.
// Формат: include/<hash>
func IncludeBlobPath(hash string) string {
	return "include/" + hash
}

// CCFlagsFileName возвращает имя файла с флагами компилятора.
func CCFlagsFileName() string {
	return "ccflags.json"
}

// CCFlagsInstallPath строит путь установки ccflags.json внутри libs/.
// Формат: <author>/<name>/ccflags.json
func CCFlagsInstallPath(author, name string) string {
	return path.Join(author, name, CCFlagsFileName())
}

// ============================================================================
// Хелперы
// ============================================================================

// ModuleName извлекает имя модуля из пути импорта.
// Пример: "std/math" → "math", "lib:author/name" → "name"
func ModuleName(importPath string) string {
	p := strings.TrimPrefix(importPath, "lib:")
	parts := strings.Split(p, "/")
	if len(parts) > 0 {
		return parts[len(parts)-1]
	}
	return p
}

// SanitizeIdentifier очищает строку для использования в идентификаторах.
// Заменяет недопустимые символы на '_'.
func SanitizeIdentifier(s string) string {
	var b strings.Builder
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_':
			b.WriteRune(r)
		case i > 0 && r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return b.String()
}
