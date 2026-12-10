package front

import (
	"fmt"
	"os"
	"path/filepath"
	"skrp/res/debug"
	"skrp/res/stdlib"
	"skrp/res/utils"
	"strings"
	"sync"
)

type LoadedModule struct {
	Path    string
	Program *Program
	Imports []string
}

type ImportManager struct {
	resolver      *ModuleResolver
	loaded        map[string]*LoadedModule
	importedFuncs []*Function
	mu            sync.Mutex
	baseDir       string

	globalAliases   map[string]string
	mainImportPaths map[string]bool

	libsDir      string
	dependencies []string
}

func NewImportManager(baseDir string) *ImportManager {
	return &ImportManager{
		resolver:        NewModuleResolver(baseDir),
		loaded:          make(map[string]*LoadedModule),
		importedFuncs:   []*Function{},
		baseDir:         baseDir,
		mainImportPaths: make(map[string]bool),
		globalAliases:   make(map[string]string),
	}
}

// SetLibraryConfig прокидывает настройки библиотек из manifest.spc.
func (im *ImportManager) SetLibraryConfig(projectDir, libsDir string, dependencies []string) {
	im.mu.Lock()
	defer im.mu.Unlock()

	if libsDir == "" {
		libsDir = "libs/"
	}
	if !filepath.IsAbs(libsDir) {
		libsDir = filepath.Join(projectDir, libsDir)
	}
	im.libsDir = libsDir
	im.dependencies = dependencies
}

func appendUniqueGlobalVars(dst []*VarDecl, src *VarDecl) []*VarDecl {
	if src == nil {
		return dst
	}
	for _, v := range dst {
		if v.Name == src.Name {
			return dst
		}
	}
	return append(dst, src)
}

func (im *ImportManager) LoadMain(path string) (*Program, error) {
	im.loaded = make(map[string]*LoadedModule)
	im.importedFuncs = []*Function{}
	im.baseDir = filepath.Dir(path)
	im.resolver.SetBaseDir(im.baseDir)
	im.resolver.ClearCache()

	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read main file %s: %v", path, err)
	}

	parser := NewParserWithFile(string(content), path)
	mainProg := parser.Parse()

	if mainProg == nil {
		return nil, fmt.Errorf("failed to parse main file: %s", path)
	}

	im.mainImportPaths = make(map[string]bool)
	for _, imp := range mainProg.Imports {
		im.mainImportPaths[imp.Path] = true
	}

	visited := make(map[string]bool)
	for _, imp := range mainProg.Imports {
		subProg, err := im.loadModuleInternal(imp.Path, visited)
		if err != nil {
			return nil, err
		}
		mainProg.GlobalIncludeC = appendUniqueStrings(mainProg.GlobalIncludeC, subProg.GlobalIncludeC)
		mainProg.ErrorDecls = appendUniqueErrors(mainProg.ErrorDecls, subProg.ErrorDecls)

		alias := imp.Alias
		isGlobal := imp.All // # означает импорт без префикса (в глобальную область видимости)

		for _, gv := range subProg.GlobalVars {
			if gv.IsExport {
				prefixed := *gv
				if isGlobal {
					// ПРИ ИМПОРТЕ С # префикс модуля НЕ добавляется
					prefixed.Name = gv.Name
					im.globalAliases[gv.Name] = gv.Name
				} else {
					// Обычный импорт: добавляем префикс модуля
					if alias == "" {
						alias = utils.ModuleName(imp.Path)
					}
					prefixed.Name = utils.GlobalVarName(utils.ModuleName(imp.Path), gv.Name)
					im.globalAliases[utils.GlobalVarAlias(alias, gv.Name)] = prefixed.Name
				}
				mainProg.GlobalVars = appendUniqueGlobalVars(mainProg.GlobalVars, &prefixed)
			}
		}

		for _, fn := range subProg.Functions {
			if fn.IsExport {
				im.importedFuncs = append(im.importedFuncs, fn)
			}
		}
	}

	mainProg.AllFunctions = make([]*Function, 0, len(mainProg.Functions)+len(im.importedFuncs))
	mainProg.AllFunctions = append(mainProg.AllFunctions, mainProg.Functions...)
	mainProg.AllFunctions = append(mainProg.AllFunctions, im.importedFuncs...)

	debug.Debug("LoadMain: Functions=%d ImportedFuncs=%d GlobalVars=%d AllFunctions=%d",
		len(mainProg.Functions), len(im.importedFuncs), len(mainProg.GlobalVars), len(mainProg.AllFunctions))
	for _, fn := range mainProg.AllFunctions {
		debug.Debug("  AllFunctions: %s -> %s", fn.Name, fn.ReturnType)
	}

	return mainProg, nil
}

// GetLoadedModule — программа загруженного модуля по пути импорта (или nil).
func (im *ImportManager) GetLoadedModule(path string) *Program {
	im.mu.Lock()
	defer im.mu.Unlock()
	if mod, ok := im.loaded[path]; ok && mod != nil {
		return mod.Program
	}
	return nil
}

// GetGlobalAlias — возвращает уникальное имя глобала модуля (например, "math.PI" → "math_PI").
func (im *ImportManager) GetGlobalAlias(fullName string) (string, bool) {
	im.mu.Lock()
	defer im.mu.Unlock()
	name, ok := im.globalAliases[fullName]
	return name, ok
}

// GetModulePath — разрешённый путь исходника загруженного модуля ("" если не загружен).
func (im *ImportManager) GetModulePath(importPath string) string {
	im.mu.Lock()
	defer im.mu.Unlock()
	if mod, ok := im.loaded[importPath]; ok && mod != nil {
		return mod.Path
	}
	return ""
}

// GetGlobalVar — ищет глобал модуля по alias и имени.
func (im *ImportManager) GetGlobalVar(alias, name string) *VarDecl {
	im.mu.Lock()
	defer im.mu.Unlock()

	fullName := alias + "." + name
	if _, ok := im.globalAliases[fullName]; !ok {
		return nil
	}
	for _, mod := range im.loaded {
		for _, gv := range mod.Program.GlobalVars {
			if gv.Name == name && gv.IsExport {
				return gv
			}
		}
	}
	return nil
}

// loadModuleInternal — внутренняя загрузка без мьютекса.
func (im *ImportManager) loadModuleInternal(path string, visited map[string]bool) (*Program, error) {
	if visited[path] {
		return nil, fmt.Errorf("circular import detected: %s", path)
	}

	if loaded, ok := im.loaded[path]; ok {
		return loaded.Program, nil
	}

	// === Библиотека ===
	if strings.HasPrefix(path, "lib:") {
		return im.loadLibraryInternal(path, visited)
	}

	// Резолвим путь
	fullPath, found, builtin := im.resolver.Resolve(path)
	if !found {
		return nil, fmt.Errorf("module not found: %s", path)
	}

	var content string

	if builtin {
		var ok bool
		content, ok = stdlib.GetModule(path)
		if !ok {
			return nil, fmt.Errorf("builtin module not found: %s", path)
		}
	} else {
		data, err := os.ReadFile(fullPath)
		if err != nil {
			return nil, fmt.Errorf("cannot read module %s: %v", path, err)
		}
		content = string(data)
	}

	var parser *Parser
	if builtin {
		parser = NewParserWithFile(content, "<builtin:"+path+">")
	} else {
		parser = NewParserWithFile(content, fullPath)
	}
	prog := parser.Parse()

	if prog == nil {
		return nil, fmt.Errorf("failed to parse module: %s", path)
	}

	ownModule := GetModuleName(path)
	for _, fn := range prog.Functions {
		fn.Module = ownModule
	}

	visited[path] = true
	for _, imp := range prog.Imports {
		subProg, err := im.loadModuleInternal(imp.Path, visited)
		if err != nil {
			return nil, err
		}

		prog.GlobalIncludeC = appendUniqueStrings(prog.GlobalIncludeC, subProg.GlobalIncludeC)
		prog.ErrorDecls = appendUniqueErrors(prog.ErrorDecls, subProg.ErrorDecls)

		for _, gv := range subProg.GlobalVars {
			if gv.IsExport {
				prog.GlobalVars = appendUniqueGlobalVars(prog.GlobalVars, gv)
			}
		}

		prog.Functions = append(prog.Functions, subProg.Functions...)
	}
	delete(visited, path)

	moduleName := GetModuleName(path)
	for _, d := range prog.ErrorDecls {
		if d.Module == "" {
			d.Module = moduleName
		}
	}

	im.loaded[path] = &LoadedModule{
		Path:    fullPath,
		Program: prog,
		Imports: getImportPaths(prog),
	}

	return prog, nil
}

// GetAllFunctions — все экспортируемые функции из загруженных модулей.
// Нужно semantic analyzer'у для построения таблицы импортов.
func (im *ImportManager) GetAllFunctions() []*Function {
	im.mu.Lock()
	defer im.mu.Unlock()
	return im.importedFuncs
}

func getImportPaths(prog *Program) []string {
	paths := make([]string, len(prog.Imports))
	for i, imp := range prog.Imports {
		paths[i] = imp.Path
	}
	return paths
}

func GetModuleName(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) > 0 {
		return parts[len(parts)-1]
	}
	return path
}

func IsExportable(fn *Function) bool {
	return fn.IsExport
}

// GetAllFunctionsInternal — ВСЕ функции из всех загруженных модулей,
// включая приватные (IsExport == false). Нужно для backend/pipeline.
func (im *ImportManager) GetAllFunctionsInternal() []*Function {
	im.mu.Lock()
	defer im.mu.Unlock()

	var allFunctions []*Function
	for _, mod := range im.loaded {
		allFunctions = append(allFunctions, mod.Program.Functions...)
	}
	return allFunctions
}

// GetExportedFunctionsInternal — только экспортируемые функции.
// Нужно для semantic: приватные функции либы не видны потребителю.
func (im *ImportManager) GetExportedFunctionsInternal() []*Function {
	im.mu.Lock()
	defer im.mu.Unlock()

	var exported []*Function
	for _, mod := range im.loaded {
		for _, fn := range mod.Program.Functions {
			if fn.IsExport {
				exported = append(exported, fn)
			}
		}
	}
	return exported
}

func appendUniqueErrors(dst []*ErrorDecl, src []*ErrorDecl) []*ErrorDecl {
	seen := make(map[string]bool, len(dst))
	for _, d := range dst {
		seen[d.Name] = true
	}
	for _, d := range src {
		if !seen[d.Name] {
			dst = append(dst, d)
			seen[d.Name] = true
		}
	}
	return dst
}

func appendUniqueStrings(dst []string, src []string) []string {
	seen := make(map[string]bool, len(dst))
	for _, s := range dst {
		seen[s] = true
	}
	for _, s := range src {
		if !seen[s] {
			dst = append(dst, s)
			seen[s] = true
		}
	}
	return dst
}

func (im *ImportManager) loadLibraryInternal(path string, visited map[string]bool) (*Program, error) {
	spec, err := ParseLibSpec(path)
	if err != nil {
		return nil, fmt.Errorf("invalid library path '%s': %w", path, err)
	}

	if im.libsDir == "" {
		return nil, fmt.Errorf(
			"libs dir is not configured; add libs[\"path/\"] to manifest.spc")
	}

	lib, file, err := FindLibrary(im.libsDir, spec)
	if err != nil {
		return nil, err
	}

	if lib.Name != spec.Name {
		return nil, fmt.Errorf(
			"library name mismatch: path says '%s', file says '%s'",
			spec.Name, lib.Name)
	}
	if lib.Author != "" && lib.Author != spec.Author {
		return nil, fmt.Errorf(
			"library author mismatch: path says '%s', file says '%s'",
			spec.Author, lib.Author)
	}

	if err := im.checkDependencies(lib, path); err != nil {
		return nil, err
	}

	// Потребитель обязан импортировать все модули, которые использует библиотека.
	// Сверяем по пути импорта: алиасы (&) и # не меняют путь.
	if im.mainImportPaths != nil {
		for _, imp := range lib.Program.Imports {
			if !im.mainImportPaths[imp.Path] {
				return nil, fmt.Errorf(
					"library %s uses module '%s', but it is not imported; add 'use %s' to your file",
					path, imp.Path, imp.Path)
			}
		}
	}

	im.loaded[path] = &LoadedModule{
		Path:    file,
		Program: lib.Program,
	}

	// Помечаем только СОБСТВЕННЫЕ функции библиотеки. У транзитивно включённых
	// модулей (например, std/io внутри либы) Module уже проставлен при их
	// загрузке — его нельзя перезаписывать, иначе либа начнёт «владеть» чужими
	// функциями (sendln, input и т.п.) и создаст коллизию с прямым импортом.
	for _, fn := range lib.Program.Functions {
		if fn.Module == "" {
			fn.Module = lib.Name
		}
	}

	visited[path] = true
	for _, imp := range lib.Program.Imports {
		if imp.IsLib {
			_, err := im.loadModuleInternal(imp.Path, visited)
			if err != nil {
				return nil, fmt.Errorf(
					"library %s depends on %s: %w", path, imp.Path, err)
			}
		}
	}
	delete(visited, path)

	return lib.Program, nil
}

// ModuleProvidesFunc — предоставляет ли модуль по пути импорта функцию fn.
// Сравнение по (Module, Name), а не по указателю: оптимизатор может
// пересоздавать объекты функций.
func (im *ImportManager) ModuleProvidesFunc(importPath string, fn *Function) bool {
	im.mu.Lock()
	defer im.mu.Unlock()
	if fn == nil {
		return false
	}
	mod, ok := im.loaded[importPath]
	if !ok || mod == nil || mod.Program == nil {
		return false
	}
	for _, f := range mod.Program.Functions {
		if f == fn {
			return true
		}
		if f.Name == fn.Name &&
			(fn.Module == "" || f.Module == "" || f.Module == fn.Module) {
			return true
		}
	}
	return false
}

// FindFunctionInScope — ищет функцию по имени внутри модулей, которые
// предоставляют owner. Нужно для внутренних вызовов (io.print → sendln).
func (im *ImportManager) FindFunctionInScope(owner *Function, name string) *Function {
	im.mu.Lock()
	defer im.mu.Unlock()
	if owner == nil {
		return nil
	}
	for _, mod := range im.loaded {
		if mod == nil || mod.Program == nil {
			continue
		}
		provides := false
		for _, f := range mod.Program.Functions {
			if f == owner ||
				(f.Name == owner.Name &&
					(owner.Module == "" || f.Module == "" || f.Module == owner.Module)) {
				provides = true
				break
			}
		}
		if !provides {
			continue
		}
		for _, f := range mod.Program.Functions {
			if f.Name == name {
				return f
			}
		}
	}
	return nil
}

func (im *ImportManager) checkDependencies(lib *Library, libPath string) error {
	if len(lib.Dependencies) == 0 {
		return nil
	}

	declared := make(map[string]bool)
	for key := range im.loaded {
		if strings.HasPrefix(key, "lib:") {
			declared[key] = true
		}
	}

	for _, dep := range im.dependencies {
		if !strings.HasPrefix(dep, "lib:") {
			dep = "lib:" + dep
		}
		declared[dep] = true
	}

	declared[libPath] = true

	for _, dep := range lib.Dependencies {
		depPath := dep
		if !strings.HasPrefix(depPath, "lib:") {
			depPath = "lib:" + depPath
		}
		if !declared[depPath] {
			return fmt.Errorf(
				"library %s requires dependency '%s', but it is not imported; "+
					"add 'use lib:%s' before 'use lib:%s'",
				libPath, dep, dep, strings.TrimPrefix(libPath, "lib:"))
		}
	}

	return nil
}
