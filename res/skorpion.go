package res

// ============================================================================
// NOTE: в этом файле используются следующие НОВЫЕ коды ошибок, которых пока
// нет в skrp/res/errors/codes.go — их нужно добавить туда отдельным патчем:
//
//   0012  — Import error
//           (сейчас ошибочно использовался 0011 = "File not found")
//
//   3111  — Library must have a name
//           (сейчас ошибочно использовался 3105 = "no exportable functions")
//
//   3200  — Cannot determine Zig install directory
//   3201  — Cannot determine Zig version to download
//   3202  — Failed to download Zig
//           (сейчас ошибочно использовались 3100 / 3103 / 3101 —
//            это коды библиотек, а не Zig)
//
// Всё остальное в этом файле — только чистка: удалены неиспользуемые
// hasArg/argValue, убраны no-op `_ = args`, консолидирован разбор
// --log-dir/--log-dir=DIR в parseFlags (раньше значение флага оставалось
// в args и ломало args[0] для команд).
// ============================================================================

import (
	"archive/zip"
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"skrp/res/backend"
	"skrp/res/cli"
	"skrp/res/debug"
	"skrp/res/errors"
	"skrp/res/front"
	"skrp/res/log"
	"skrp/res/midlevel"
	"skrp/res/skpkg"
	"skrp/res/utils"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/term"
)

// currentSkorpionVersion — текущая версия Skorpion.
var currentSkorpionVersion string

// skorpionRepo — GitHub-репозиторий для проверки обновлений.
// Формат: "<owner>/<repo>".
const skorpionRepo = "iamtowvee/skorpion"

// Braille-спиннер: 8 кадров, полный цикл за 0.5 сек
var spinnerFrames = []string{"⠧", "⠏", "⠋", "⠽", "⠼", "⠓", "⠋", "⠏"}
var spinnerInterval = 500 * time.Millisecond / time.Duration(len(spinnerFrames))

// ============================================================
// Update check state
// ============================================================

var (
	zigCheckResult      *zigCheck
	zigCheckMu          sync.Mutex
	skorpionCheckResult *skorpionCheck
	skorpionCheckMu     sync.Mutex
)

type zigCheck struct {
	Installed string // установленная версия, "" если нет
	Latest    string // последняя версия, "" если не удалось получить
	HasLocal  bool   // установлен ли Zig локально
	HasSystem bool   // найден ли Zig в PATH
}

type skorpionCheck struct {
	Current string // текущая версия Skorpion
	Latest  string // последняя версия с GitHub, "" если не удалось
}

// ============================================================
// Progress bar
// ============================================================

type progressWriter struct {
	total      int64
	written    int64
	barWidth   int
	startTime  time.Time
	stopChan   chan struct{}
	doneChan   chan struct{}
	lastRender atomic.Int64
}

func newProgressWriter(total int64) *progressWriter {
	return &progressWriter{
		total:     total,
		barWidth:  10,
		startTime: time.Now(),
		stopChan:  make(chan struct{}),
		doneChan:  make(chan struct{}),
	}
}

func (pw *progressWriter) Write(p []byte) (int, error) {
	n := len(p)
	atomic.AddInt64(&pw.written, int64(n))
	return n, nil
}

func (pw *progressWriter) Start() {
	go pw.renderLoop()
}

func (pw *progressWriter) Stop() {
	close(pw.stopChan)
	<-pw.doneChan
	pw.render(100)
	fmt.Println()
}

func (pw *progressWriter) renderLoop() {
	defer close(pw.doneChan)

	ticker := time.NewTicker(spinnerInterval)
	defer ticker.Stop()

	frame := 0
	for {
		select {
		case <-pw.stopChan:
			return
		case <-ticker.C:
			written := atomic.LoadInt64(&pw.written)
			var percent int
			if pw.total > 0 {
				percent = int(written * 100 / pw.total)
			}
			pw.renderWithSpinner(percent, spinnerFrames[frame])
			frame = (frame + 1) % len(spinnerFrames)
		}
	}
}

func (pw *progressWriter) render(percent int) {
	pw.renderWithSpinner(percent, " ")
}

func (pw *progressWriter) renderWithSpinner(percent int, spinner string) {
	if percent > 100 {
		percent = 100
	}
	if percent < 0 {
		percent = 0
	}

	filled := percent * pw.barWidth / 100
	bar := strings.Repeat("|", filled) + strings.Repeat(".", pw.barWidth-filled)

	fmt.Printf("\r%s [%s] %d%%", spinner, bar, percent)
}

// downloadWithProgress — скачивает URL в dst с прогресс-баром.
func downloadWithProgress(url, dst string) error {
	client := &http.Client{Timeout: 60 * time.Second}

	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	pw := newProgressWriter(resp.ContentLength)
	pw.Start()
	defer pw.Stop()

	_, err = io.Copy(out, io.TeeReader(resp.Body, pw))
	return err
}

// ============================================================
// Flags
// ============================================================

var (
	showTokens        bool
	showAST           bool
	saveC             bool
	uncolored         bool
	noOptimize        bool
	buildPath         string
	noCheckZigUpdates bool
	noCheckUpdates    bool
	logsOnly          bool
	dryRun            bool
	assumeYes         bool
	removeAll         bool
	projectDir        string
)

var commandFailed bool

func CommandFailed() bool { return commandFailed }

// ============================================================
// Entry point
// ============================================================

func InitLang(args []string, v string) {
	currentSkorpionVersion = v
	errors.InitErrors()
	defer errors.CloseErrors()

	// 1. Предварительный проход: ищем --path=... (до парсинга флагов)
	projectPath := "."
	for _, arg := range args {
		if strings.HasPrefix(arg, "--path=") {
			projectPath = arg[7:]
			break
		}
	}

	// 2. Парсим флаги (нужно ДО проверок — чтобы знать, отключены ли они)
	args = parseFlags(args)

	// 3. Запускаем фоновые проверки
	if !noCheckZigUpdates {
		go checkZigInBackground()
	}
	if !noCheckUpdates {
		go checkSkorpionInBackground()
	}

	if len(args) < 1 {
		printHelp()
		return
	}

	// 4. Читаем manifest.spc (если он есть)
	configPath := filepath.Join(projectPath, "manifest.spc")
	cfg := front.ParseConfig(configPath)

	// 5. Применяем env
	if cfg != nil && len(cfg.Env) > 0 {
		for _, envVar := range cfg.Env {
			parts := strings.SplitN(envVar, "=", 2)
			if len(parts) == 2 {
				os.Setenv(parts[0], parts[1])
			}
		}
	}

	// 6. Добавляем execute в конец args
	if cfg != nil && len(cfg.Execute) > 0 {
		args = append(args, cfg.Execute...)
	}

	switch args[0] {
	case "build":
		buildProject()
	case "test":
		testProject()
	case "build-lib":
		buildLib(projectPath)
	case "setup-zig":
		setupZig(args[1:])
	case "--explain", "-e":
		if len(args) > 1 {
			errors.ExplainError(args[1])
		} else {
			fmt.Println("Usage: skorpion --explain <error-code>")
			fmt.Println("Example: skorpion --explain Err+1043")
		}

	case "add-win-profile":
		cli.HandleAddProfile(args, "windows")
	case "edit-win-profile":
		cli.HandleEditProfile(args, "windows")
	case "set-win-profile":
		cli.HandleSetProfile(args, "windows")
	case "del-win-profile":
		cli.HandleDeleteProfile(args, "windows")
	case "--win-profile-list":
		cli.HandleProfileList("windows")
	case "--current-win-profile":
		cli.HandleCurrentProfile("windows")

	case "add-linux-profile":
		cli.HandleAddProfile(args, "linux")
	case "edit-linux-profile":
		cli.HandleEditProfile(args, "linux")
	case "set-linux-profile":
		cli.HandleSetProfile(args, "linux")
	case "del-linux-profile":
		cli.HandleDeleteProfile(args, "linux")
	case "--linux-profile-list":
		cli.HandleProfileList("linux")
	case "--current-linux-profile":
		cli.HandleCurrentProfile("linux")

	case "color":
		cli.HandleColor(args)
	case "updates":
		cli.HandleUpdates(args)
	case "--colors":
		cli.HandleShowColors()
	case "--updates":
		cli.HandleShowUpdates()

	case "clear-cache":
		if !handleClearCache() {
			commandFailed = true
		}
	case "clear-local":
		if !handleClearLocal(projectPath) {
			commandFailed = true
		}
	case "pack":
		if !handlePack(projectPath, args[1:]) {
			commandFailed = true
		}
	case "put":
		if !handlePut(projectPath, args[1:]) {
			commandFailed = true
		}

	case "--help", "-h":
		printHelp()
	case "--version", "-v":
		printVersion()

	default:
		fmt.Printf(cli.Colors.Error("Unknown command: %s\n"), args[0])
		fmt.Println(cli.Colors.Warning("Run 'skorpion --help' for usage"))
	}

	printUpdateWarnings()
}

// ============================================================
// Flag parsing
// ============================================================

func parseFlags(args []string) []string {
	var result []string
	showTokens = false
	showAST = false
	saveC = false
	uncolored = false
	noOptimize = false
	buildPath = "."
	noCheckZigUpdates = false
	noCheckUpdates = false
	logsOnly = false
	dryRun = false
	assumeYes = false
	removeAll = false
	projectDir = "."

	for i := 0; i < len(args); i++ {
		arg := args[i]

		// --log-dir / --log-dir=DIR уже обработаны в main.go::preParseLogDir
		// (env SK_LOG_DIR выставлен). Здесь только «съедаем» токены,
		// чтобы они не попали в результат.
		if arg == "--log-dir" {
			if i+1 < len(args) {
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "--log-dir=") {
			continue
		}

		switch arg {
		case "--tokens", "-T":
			showTokens = true
		case "--ast", "-A":
			showAST = true
		case "--save-c", "-C":
			saveC = true
		case "--uncolored", "-U":
			uncolored = true
			cli.Colors.Disable()
			cli.ColorSettings.Enabled = false
			debug.SetColored(false)
		case "--no-optimize", "-N":
			noOptimize = true
		case "--noCheckZigUpdates", "-nCZU":
			noCheckZigUpdates = true
		case "--local-log", "-LL":
			// env SK_LOCAL_LOG уже выставлен в main.go::preParseLogDir.
			// Оставляем no-op, чтобы «съесть» флаг.
		case "--noCheckUpdates", "-nCU":
			noCheckUpdates = true
		case "--logs-only", "-LO":
			logsOnly = true
		case "--dry-run", "-DR":
			dryRun = true
		case "--yes", "-y":
			assumeYes = true
		case "--all":
			removeAll = true
		default:
			if strings.HasPrefix(arg, "--project=") {
				projectDir = strings.TrimPrefix(arg, "--project=")
				continue
			}
			if strings.HasPrefix(arg, "--path=") {
				buildPath = arg[7:]
				continue
			}
			result = append(result, arg)
		}
	}

	return result
}

// ============================================================
// clear-cache
// ============================================================

// handleClearCache удаляет общий кэш Skorpion:
//
//	<CacheRoot>/logs/           (все проекты)
//	<CacheRoot>/zig/            (если не --logs-only)
//	<CacheRoot>/profiles.json   (если не --logs-only)
//
// Флаги берутся из parseFlags (глобальные):
//
//	logsOnly, dryRun, assumeYes
//
// Возвращает false, если что-то не удалилось.
func handleClearCache() bool {
	currentLog := log.Path() // "" если лог не открыт (StartReadOnly / clear-*)
	root := log.CacheRoot()

	targets := []string{log.LogsRoot()}
	if !logsOnly {
		targets = append(targets,
			filepath.Join(root, "zig"),
			filepath.Join(root, "profiles.json"),
		)
	}

	var existing []string
	var totalBytes int64
	for _, t := range targets {
		if st, err := os.Stat(t); err == nil {
			existing = append(existing, t)
			totalBytes += dirSize(t, st)
		}
	}

	if len(existing) == 0 {
		fmt.Println(cli.Colors.Info("Nothing to clear — cache is already empty."))
		return true
	}

	fmt.Printf(cli.Colors.Bold("Skorpion cache: %s\n"), root)
	fmt.Printf(cli.Colors.Dim("Will remove %d item(s), %s:\n"),
		len(existing), humanSize(totalBytes))
	for _, t := range existing {
		st, _ := os.Stat(t)
		fmt.Printf("  %s %s %s\n",
			cli.BRIGHT_RED+"-"+cli.RESET, t,
			cli.Colors.Dim("("+humanSize(dirSize(t, st))+")"))
	}
	fmt.Println()

	if dryRun {
		fmt.Println(cli.Colors.Warning("Dry run — nothing was removed."))
		return true
	}

	if !assumeYes && !confirm("Remove these?", false) {
		fmt.Println(cli.Colors.Info("Cancelled."))
		return true
	}

	failed := false
	for _, t := range existing {
		// Не пытаемся удалить папку/файл, в котором лежит текущий лог.
		// (На Windows открытый файл нельзя удалить — ERROR_SHARING_VIOLATION.)
		var err error
		if currentLog != "" &&
			(t == currentLog || strings.HasPrefix(currentLog, t+string(os.PathSeparator))) {
			err = removeAllExcept(t, currentLog)
		} else {
			err = os.RemoveAll(t)
		}
		if err != nil {
			failed = true
			fmt.Println(cli.Colors.Error("  failed: " + t + ": " + err.Error()))
		}
	}
	if failed {
		fmt.Println(cli.Colors.Error("Some cache entries could not be removed."))
		return false
	}

	fmt.Println(cli.Colors.Success("Cache cleared."))
	return true
}

// ============================================================
// removeAllExcept
// ============================================================

// removeAllExcept удаляет path, но сохраняет файл keep и его родителей.
// После удаления — пытается удалить пустые родительские папки keep,
// если они пусты (сам keep и его прямые родители не трогаются).
//
// Если keep не внутри path — обычный os.RemoveAll(path).
func removeAllExcept(path, keep string) error {
	if keep == "" || !strings.HasPrefix(keep, path+string(os.PathSeparator)) {
		return os.RemoveAll(path)
	}

	var firstErr error
	err := filepath.Walk(path, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return nil // продолжаем обход
		}
		if p == keep {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.IsDir() {
			return nil // папки удалим после обхода
		}
		if rmErr := os.Remove(p); rmErr != nil && firstErr == nil {
			firstErr = rmErr
		}
		return nil
	})
	if err != nil && firstErr == nil {
		firstErr = err
	}

	removeEmptyDirs(path, keep)
	return firstErr
}

// removeEmptyDirs удаляет пустые папки внутри root, кроме тех,
// в которых лежит keep (и самого keep).
func removeEmptyDirs(root, keep string) {
	var dirs []string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && info != nil && info.IsDir() && p != root {
			dirs = append(dirs, p)
		}
		return nil
	})

	// Глубокие — первыми, чтобы после удаления пустая родительская
	// тоже стала пустой.
	sort.Slice(dirs, func(i, j int) bool {
		return strings.Count(dirs[i], string(os.PathSeparator)) >
			strings.Count(dirs[j], string(os.PathSeparator))
	})

	for _, d := range dirs {
		if keep != "" && strings.HasPrefix(keep, d+string(os.PathSeparator)) {
			continue // keep внутри — не трогаем
		}
		_ = os.Remove(d) // удалит, только если пуста
	}
}

// handleClearLocal удаляет логи ТЕКУЩЕГО проекта:
//
//	<projectDir>/logs/*.log           (локальные; с --all — всю папку)
//	<CacheRoot>/logs/<proj>__<ver>/   (глобальные для этого проекта)
//
// Флаги берутся из parseFlags (глобальные):
//
//	projectDir, removeAll, dryRun, assumeYes
//
// Возвращает false, если что-то не удалилось.
func handleClearLocal(defaultProject string) bool {
	currentLog := log.Path()

	projDir := projectDir
	if projDir == "" || projDir == "." {
		projDir = defaultProject
	}
	if projDir == "" {
		projDir = "."
	}

	var targets []string

	// 1. Локальные логи.
	local := log.LocalLogDir(projDir)
	if _, err := os.Stat(local); err == nil {
		if removeAll {
			targets = append(targets, local)
		} else {
			entries, _ := os.ReadDir(local)
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
					continue
				}
				targets = append(targets, filepath.Join(local, e.Name()))
			}
		}
	}

	// 2. Глобальные логи этого проекта.
	cfg := front.ParseConfig(filepath.Join(projDir, "manifest.spc"))
	if cfg != nil && (cfg.Name != "" || cfg.Version != "") {
		global := log.ProjectLogDir(cfg.Name, cfg.Version)
		if _, err := os.Stat(global); err == nil {
			targets = append(targets, global)
		}
	}

	if len(targets) == 0 {
		fmt.Println(cli.Colors.Info("Nothing to clear — no logs for this project."))
		return true
	}

	fmt.Println(cli.Colors.Bold("Will remove:"))
	for _, t := range targets {
		fmt.Printf("  %s %s\n", cli.BRIGHT_RED+"-"+cli.RESET, t)
	}
	fmt.Println()

	if dryRun {
		fmt.Println(cli.Colors.Warning("Dry run — nothing was removed."))
		return true
	}

	if !assumeYes && !confirm("Remove these?", false) {
		fmt.Println(cli.Colors.Info("Cancelled."))
		return true
	}

	failed := false
	for _, t := range targets {
		var err error
		if currentLog != "" &&
			(t == currentLog || strings.HasPrefix(currentLog, t+string(os.PathSeparator))) {
			err = removeAllExcept(t, currentLog)
		} else {
			err = os.RemoveAll(t)
		}
		if err != nil {
			failed = true
			fmt.Println(cli.Colors.Error("  failed: " + t + ": " + err.Error()))
		}
	}
	if failed {
		fmt.Println(cli.Colors.Error("Some log entries could not be removed."))
		return false
	}

	fmt.Println(cli.Colors.Success("Local logs cleared."))
	return true
}

// ============================================================
// Хелперы
// ============================================================

// confirm спрашивает подтверждение в стиле Vite:
//
//	Message: No | Yes
//
// с подсветкой активного варианта.
//
// Tab / ← / → — переключить Yes ↔ No.
// Enter        — подтвердить подсвеченный.
// y / Y        — сразу Yes (быстрый путь).
// n / N        — сразу No.
// Esc / Ctrl+C — отмена (No).
//
// Если stdin не TTY — возвращает defaultYes.
func confirm(question string, defaultYes bool) bool {
	if !isTerminal(os.Stdin) {
		return defaultYes
	}

	if uncolored {
		return confirmText(question, defaultYes)
	}

	fd := int(os.Stdin.Fd())
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		// fallback: простой текстовый ввод
		fmt.Printf("%s [y/n] ", cli.Colors.Warning(question))
		var answer string
		fmt.Scanln(&answer)
		answer = strings.ToLower(strings.TrimSpace(answer))
		return answer == "y" || answer == "yes"
	}
	defer term.Restore(fd, oldState)

	fmt.Print("\033[?25l")
	defer fmt.Print("\033[?25h")

	selectedYes := defaultYes
	reader := bufio.NewReader(os.Stdin)

	render := func() {
		var yes, no string
		if selectedYes {
			yes = cli.Colors.Colorize(
				cli.GREEN+cli.BG_BLACK+cli.UNDER, " Yes "+cli.RESET)
			no = cli.Colors.Colorize(
				cli.BRIGHT_BLACK+cli.BG_BLACK, " No "+cli.RESET)
		} else {
			yes = cli.Colors.Colorize(
				cli.BRIGHT_BLACK+cli.BG_BLACK, " Yes "+cli.RESET)
			no = cli.Colors.Colorize(
				cli.BRIGHT_RED+cli.BG_BLACK+cli.UNDER, " No "+cli.RESET)
		}
		// \r + очистка строки + перерисовка
		fmt.Printf("\r    \x1b[2K%s    %s    %s|%s    %s", question, no, cli.BLACK, cli.RESET, yes)
	}

	render()

	for {
		b, err := reader.ReadByte()
		if err != nil {
			fmt.Printf("\n")
			return defaultYes
		}

		switch b {
		case '\t', ' ': // Tab / пробел — переключить
			selectedYes = !selectedYes
			render()
		case '\r', '\n': // Enter — подтвердить
			fmt.Printf("\n")
			return selectedYes
		case 0x1b: // ESC-последовательность (стрелки)
			b1, _ := reader.ReadByte()
			b2, _ := reader.ReadByte()
			if b1 == '[' && (b2 == 'C' || b2 == 'D') { // → или ←
				selectedYes = !selectedYes
				render()
			} else {
				// одиночный Esc — отмена
				fmt.Printf("\n")
				return false
			}
		case 'y', 'Y':
			fmt.Printf("\n")
			return true
		case 'n', 'N':
			fmt.Printf("\n")
			return false
		case 0x03: // Ctrl+C
			fmt.Printf("\n")
			os.Exit(130)
		}
	}
}

// confirmText — обычный текстовый ввод [y/n].
func confirmText(question string, defaultYes bool) bool {
	suffix := "[y/n]"
	if defaultYes {
		suffix = "[Y/n]"
	}

	fmt.Printf("%s %s ", cli.Colors.Warning(question), suffix)

	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return defaultYes
	}
	answer := strings.ToLower(strings.TrimSpace(line))

	switch answer {
	case "y", "yes":
		return true
	case "n", "no":
		return false
	case "":
		return defaultYes
	default:
		return defaultYes
	}
}

// isTerminal — true, если f — TTY.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func dirSize(path string, st os.FileInfo) int64 {
	if st == nil {
		return 0
	}
	if !st.IsDir() {
		return st.Size()
	}
	var total int64
	_ = filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func humanSize(n int64) string {
	const (
		KB = 1024
		MB = 1024 * KB
		GB = 1024 * MB
	)
	switch {
	case n >= GB:
		return fmt.Sprintf("%.1f GB", float64(n)/GB)
	case n >= MB:
		return fmt.Sprintf("%.1f MB", float64(n)/MB)
	case n >= KB:
		return fmt.Sprintf("%.1f KB", float64(n)/KB)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// ============================================================
// setup-zig command
// ============================================================

func setupZig(args []string) {
	startTime := time.Now()

	force := false
	for _, a := range args {
		if a == "--force" {
			force = true
		}
	}

	fmt.Println(cli.Colors.Bold(cli.Colors.Cyan("Setting up Zig...")))

	zigDir, err := zigInstallDir()
	if err != nil {
		errors.NewFatalError("3200", fmt.Sprintf("Cannot determine Zig install dir: %v", err), 0, 0, "")
		printErrorReport(startTime, "", nil)
		os.Exit(1)
		return
	}

	zigPath := filepath.Join(zigDir, zigExeName())

	var installedVersion string
	if _, err := os.Stat(zigPath); err == nil {
		installedVersion, _ = getZigVersion(zigPath)
	}

	fmt.Println(cli.Colors.Info("Checking latest Zig version..."))
	latestVersion, err := fetchLatestZigVersion()
	if err != nil {
		fmt.Println(cli.Colors.Warning("Cannot fetch latest version: " + err.Error()))

		if installedVersion != "" && !force {
			fmt.Printf(cli.Colors.Success("Zig already installed: %s\n"), installedVersion)
			return
		}

		errors.NewFatalError("3201",
			"Cannot determine Zig version to download and no local Zig found", 0, 0, "")
		printErrorReport(startTime, "", nil)
		os.Exit(1)
		return
	}

	fmt.Printf(cli.Colors.Info("Latest Zig: %s\n"), latestVersion)

	if installedVersion != "" && !force {
		if compareVersions(installedVersion, latestVersion) >= 0 {
			fmt.Printf(cli.Colors.Success("Zig already installed: %s\n"), installedVersion)
			fmt.Println(cli.Colors.Info("Use --force to re-download."))
			return
		}

		fmt.Println(cli.BG_YELLOW + cli.BLACK + " WARNING " + cli.RESET +
			" New zig version available: " +
			cli.BRIGHT_WHITE + latestVersion + cli.RESET +
			cli.BRIGHT_BLACK + " (current: " + installedVersion + ")" + cli.RESET)
		fmt.Println(cli.Colors.Info("Updating..."))
	}

	if err := downloadZigWithFallback(zigDir, latestVersion); err != nil {
		errors.NewFatalError("3202", fmt.Sprintf("Failed to download Zig: %v", err), 0, 0, "")
		printErrorReport(startTime, "", nil)
		os.Exit(1)
		return
	}

	fmt.Println(cli.Colors.Success("Zig installed successfully!"))
	fmt.Println(cli.Colors.Info(fmt.Sprintf("Location: %s", zigDir)))
}

// ============================================================
// build command
// ============================================================

func buildProject() {
	startTime := time.Now()

	fmt.Println(cli.Colors.Bold(cli.Colors.Cyan("Building Skorpion project...")))

	projectPath := buildPath

	configPath := filepath.Join(projectPath, "manifest.spc")
	cfg := front.ParseConfig(configPath)
	if cfg == nil {
		errors.NewFatalError("0010", "Cannot read manifest.spc", 0, 0, "manifest.spc")
		printErrorReport(startTime, "manifest.spc", nil)
		return
	}

	mainFile := cfg.Main
	if mainFile == "" {
		mainFile = "main.sk"
	}
	mainFile = filepath.Join(projectPath, mainFile)

	// Читаем ccflags.json из всех установленных библиотек.
	extraLinux, extraWindows, extraDarwin := collectLibraryCCFlags(projectPath, cfg)
	cfg.LinuxCCFlags = appendUnique(cfg.LinuxCCFlags, extraLinux...)
	cfg.WindowsCCFlags = appendUnique(cfg.WindowsCCFlags, extraWindows...)
	cfg.DarwinCCFlags = appendUnique(cfg.DarwinCCFlags, extraDarwin...)

	content, err := os.ReadFile(mainFile)
	if err != nil {
		errors.NewFatalError("0011", fmt.Sprintf("Cannot read %s", mainFile), 0, 0, mainFile)
		printErrorReport(startTime, mainFile, nil)
		return
	}
	sourceLines := strings.Split(string(content), "\n")

	// Резолвер: main.sk отдаём уже прочитанным, остальные (включая builtin)
	// resolves сам errors.resolveSource.
	errors.SetSourceResolver(func(path string) []string {
		if path == mainFile {
			return sourceLines
		}
		return nil // пусть errors.resolveSource сам разбирается (builtin/os.ReadFile)
	})
	defer errors.SetSourceResolver(nil)

	mainProg, im, err := front.LoadProgramWithConfig(mainFile, projectPath, cfg.LibsDir, cfg.Dependencies)
	if err != nil {
		errors.NewFatalError("0012", fmt.Sprintf("Import error: %v", err), 0, 0, mainFile)
		printErrorReport(startTime, mainFile, sourceLines)
		os.Exit(1)
		return
	}

	debug.Debug("DEBUG: mainProg.Imports count = %d\n", len(mainProg.Imports))
	for _, imp := range mainProg.Imports {
		debug.Debug("DEBUG: Import Path=%s Alias=%s\n", imp.Path, imp.Alias)
	}

	if showTokens {
		fmt.Println(cli.Colors.Bold(cli.Colors.Yellow("\n=== Tokens ===")))
		lexer := front.NewLexer(string(content))
		tok := lexer.NextToken()
		for tok.Type != front.TOKEN_EOF {
			fmt.Printf("%s: %q\n", cli.Colors.Cyan(tok.Type.String()), tok.Literal)
			tok = lexer.NextToken()
		}
		fmt.Println()

		if errors.HasFatal() {
			printErrorReport(startTime, mainFile, sourceLines)
			os.Exit(1)
			return
		}
	}

	fmt.Printf(cli.Colors.Info("Parsed %d functions\n"), len(mainProg.Functions))

	if showAST {
		fmt.Println(cli.Colors.Bold(cli.Colors.Yellow("\n=== AST ===")))
		printAST(mainProg, 0)
		fmt.Println()
	}

	semantic := midlevel.NewSemanticAnalyzer(mainProg)
	semantic.SetImportManager(im)

	if !semantic.Analyze() {
		if len(semantic.Errors) > 0 {
			for _, e := range semantic.Errors {
				code := e.Code
				if code == "" {
					code = "0000"
				}
				errors.NewError(code, e.Message, e.Line, e.Column, e.File)
			}
		}
		printErrorReport(startTime, mainFile, sourceLines)
		os.Exit(1)
		return
	}
	fmt.Println(cli.Colors.Success("Semantic analysis passed"))

	// Functions — то, что видит semantic:
	// локальные + ТОЛЬКО экспортируемые импортированные.
	visibleFunctions := make([]*front.Function, len(mainProg.Functions))
	copy(visibleFunctions, mainProg.Functions)

	importedExported := im.GetExportedFunctionsInternal()
	visibleFunctions = append(visibleFunctions, importedExported...)

	// AllFunctions — то, что видит backend/pipeline:
	// локальные + ВСЕ импортированные (включая приватные либы).
	allFunctions := make([]*front.Function, len(mainProg.Functions))
	copy(allFunctions, mainProg.Functions)

	importedAll := im.GetAllFunctionsInternal()
	allFunctions = append(allFunctions, importedAll...)

	mergedProg := &front.Program{
		Imports:        mainProg.Imports,
		Functions:      visibleFunctions,
		ErrorDecls:     mainProg.ErrorDecls,
		GlobalVars:     mainProg.GlobalVars,
		GlobalIncludeC: mainProg.GlobalIncludeC,
		AllFunctions:   allFunctions,
	}

	var optProg *front.Program
	if noOptimize {
		optProg = mergedProg
		fmt.Println(cli.Colors.Warning("Optimization skipped (--no-optimize)"))
	} else {
		mid := midlevel.NewMidLevel(mergedProg)
		optProg = mid.OptimizeIR()
		fmt.Println(cli.Colors.Success("Optimization complete"))
	}

	pipeline := backend.NewPipeline(optProg, cfg, currentSkorpionVersion, im)
	ir := pipeline.Process()
	fmt.Printf(cli.Colors.Info("Generated IR with %d functions\n"), len(ir.Functions))

	pm := cli.NewProfileManager()

	buildConfig := &backend.BuildConfig{
		ProfileManager: pm,
		Targets:        cfg.Target,
		OutputName:     cfg.BuildOutName,
		OutputDir:      cfg.BuildOutPath,
		IsTest:         false,
		LinuxCCFlags:   cfg.LinuxCCFlags,
		WindowsCCFlags: cfg.WindowsCCFlags,
		DarwinCCFlags:  cfg.DarwinCCFlags,
	}

	if buildConfig.OutputName == "" {
		buildConfig.OutputName = cfg.Name + "_" + cfg.Version
	}
	if buildConfig.OutputDir == "" {
		buildConfig.OutputDir = "bin/"
	}
	if buildConfig.OutputName == "" {
		buildConfig.OutputName = "myapp"
	}

	if err := os.MkdirAll(buildConfig.OutputDir, 0755); err != nil {
		errors.NewFatalError("0022", fmt.Sprintf("Cannot create output directory: %v", err), 0, 0, "")
		printErrorReport(startTime, mainFile, sourceLines)
		os.Exit(1)
		return
	}

	fmt.Println("Generating C code...")
	back := backend.NewBackend(optProg)
	cCode := back.GenCFromIR(ir)

	if saveC {
		cFileName := filepath.Join(buildConfig.OutputDir, "output.c")
		if err := os.WriteFile(cFileName, []byte(cCode), 0644); err == nil {
			fmt.Printf(cli.Colors.Info("C code saved to: %s\n"), cFileName)
		}
	}

	fmt.Println("Building binary...")
	if !back.Build(ir, buildConfig) {
		printErrorReport(startTime, mainFile, sourceLines)
		os.Exit(1)
		return
	}

	if errors.HasWarnings() {
		printErrorReport(startTime, mainFile, sourceLines)
	}

	fmt.Println(cli.Colors.Success("Build successful!"))
}

func testProject() {
	fmt.Println(cli.Colors.Bold(cli.Colors.Cyan("Testing Skorpion project...")))
	// TODO: Реализовать тестирование
}

// buildLib собирает .sklib из проекта.
func buildLib(projectPath string) {
	startTime := time.Now()

	fmt.Println(cli.Colors.Bold(cli.Colors.Cyan("Building Skorpion library...")))

	configPath := filepath.Join(projectPath, "manifest.spc")
	cfg := front.ParseConfig(configPath)
	if cfg == nil {
		errors.NewFatalError("0010", "Cannot read manifest.spc", 0, 0, "manifest.spc")
		printErrorReport(startTime, "manifest.spc", nil)
		return
	}

	if cfg.Name == "" {
		errors.NewFatalError("3111", "Library must have a name in manifest.spc", 0, 0, "")
		printErrorReport(startTime, "", nil)
		return
	}
	if len(cfg.Authors) == 0 {
		errors.NewFatalError("3108",
			"Library must declare at least one author: authors[(\"your-name\")]",
			0, 0, "manifest.spc")
		printErrorReport(startTime, "manifest.spc", nil)
		os.Exit(1)
		return
	}
	if cfg.Version == "" {
		cfg.Version = "0.0.0"
	}

	mainFile := cfg.Main
	if mainFile == "" {
		mainFile = "main.sk"
	}
	mainFile = filepath.Join(projectPath, mainFile)

	content, err := os.ReadFile(mainFile)
	if err != nil {
		errors.NewFatalError("0011", fmt.Sprintf("Cannot read %s", mainFile), 0, 0, mainFile)
		printErrorReport(startTime, mainFile, nil)
		return
	}
	sourceLines := strings.Split(string(content), "\n")

	errors.SetSourceResolver(func(path string) []string {
		if path == mainFile {
			return sourceLines
		}
		return nil
	})
	defer errors.SetSourceResolver(nil)

	// Парсим с учётом импортов и настроек библиотек
	mainProg, im, err := front.LoadProgramWithConfig(
		mainFile, projectPath, cfg.LibsDir, cfg.Dependencies)
	if err != nil {
		errors.NewFatalError("0012", fmt.Sprintf("Import error: %v", err), 0, 0, mainFile)
		printErrorReport(startTime, mainFile, sourceLines)
		os.Exit(1)
		return
	}

	// Functions — то, что видит semantic:
	// свои функции + ТОЛЬКО экспортируемые импортированные.
	visibleFunctions := make([]*front.Function, len(mainProg.Functions))
	copy(visibleFunctions, mainProg.Functions)

	for _, fn := range im.GetExportedFunctionsInternal() {
		visibleFunctions = append(visibleFunctions, fn)
	}

	// AllFunctions — то, что видит backend/pipeline:
	// свои + ВСЕ импортированные (включая приватные либы-зависимостей).
	allFunctions := make([]*front.Function, len(mainProg.Functions))
	copy(allFunctions, mainProg.Functions)

	for _, fn := range im.GetAllFunctionsInternal() {
		allFunctions = append(allFunctions, fn)
	}

	mergedProg := &front.Program{
		Imports:        mainProg.Imports,
		Functions:      visibleFunctions,
		ErrorDecls:     mainProg.ErrorDecls,
		GlobalVars:     mainProg.GlobalVars,
		GlobalIncludeC: mainProg.GlobalIncludeC,
		AllFunctions:   allFunctions,
	}

	semantic := midlevel.NewSemanticAnalyzer(mergedProg)
	semantic.SetImportManager(im)
	semantic.SetLibraryMode(true) // либе не нужен main()

	if !semantic.Analyze() {
		for _, e := range semantic.Errors {
			code := e.Code
			if code == "" {
				code = "0000"
			}
			errors.NewError(code, e.Message, e.Line, e.Column, e.File)
		}
		printErrorReport(startTime, mainFile, sourceLines)
		os.Exit(1)
		return
	}
	fmt.Println(cli.Colors.Success("Semantic analysis passed"))

	// Для оптимизации нужен ВЕСЬ набор функций (и приватные, и экспортируемые),
	// иначе приватные не попадут в .sklib.
	optInput := &front.Program{
		Imports:        mergedProg.Imports,
		Functions:      mergedProg.AllFunctions,
		ErrorDecls:     mergedProg.ErrorDecls,
		GlobalVars:     mergedProg.GlobalVars,
		GlobalIncludeC: mergedProg.GlobalIncludeC,
		AllFunctions:   mergedProg.AllFunctions,
	}
	mid := midlevel.NewMidLevel(optInput)
	optProg := mid.OptimizeIR()
	fmt.Println(cli.Colors.Success("Optimization complete"))

	// В .sklib идут ВСЕ функции либы — и экспортируемые, и приватные.
	// Приватные (с '*') нужны, чтобы их могли вызывать другие функции
	// либы (например, sendln вызывает __sk__std_io_send).
	// Потребителю они не видны — см. GetExportedFunctionsInternal.
	libFunctions := make([]*front.Function, 0, len(optProg.Functions))
	for _, fn := range optProg.Functions {
		libFunctions = append(libFunctions, fn)
	}

	// Должна быть хотя бы одна экспортируемая функция.
	hasExported := false
	for _, fn := range libFunctions {
		if fn.IsExport {
			hasExported = true
			break
		}
	}
	if !hasExported {
		errors.NewWarning("3105",
			"Library has no exportable functions (all functions are marked with '*' — the library will be empty for consumers)",
			0, 0, mainFile)
		printErrorReport(startTime, mainFile, sourceLines)
		return
	}

	libProg := &front.Program{
		Imports:        collectUsedImports(mainProg, im),
		Functions:      libFunctions,
		ErrorDecls:     optProg.ErrorDecls,
		GlobalVars:     optProg.GlobalVars,
		GlobalIncludeC: optProg.GlobalIncludeC,
		AllFunctions:   nil,
	}

	lib := &front.Library{
		Name:         cfg.Name,
		Author:       cfg.Authors[0],
		Version:      cfg.Version,
		Dependencies: cfg.Dependencies,
		Program:      libProg,
	}

	// Пишем в bin/
	outDir := cfg.BuildOutPath
	if outDir == "" {
		outDir = "bin/"
	}
	outDir = filepath.Join(projectPath, outDir)

	if err := os.MkdirAll(outDir, 0755); err != nil {
		errors.NewFatalError("0022",
			fmt.Sprintf("Cannot create output directory: %v", err), 0, 0, "")
		printErrorReport(startTime, mainFile, sourceLines)
		os.Exit(1)
		return
	}

	outName := utils.LibraryFileName(cfg.Name, cfg.Version)
	outPath := filepath.Join(outDir, outName)

	if err := front.WriteLibrary(outPath, lib); err != nil {
		errors.NewFatalError("3104",
			fmt.Sprintf("Cannot write .sklib: %v", err), 0, 0, outPath)
		printErrorReport(startTime, mainFile, sourceLines)
		os.Exit(1)
		return
	}

	fmt.Printf(cli.Colors.Success("Library built: %s\n"), outPath)
	fmt.Printf(cli.Colors.Info("Functions: %d, Errors: %d\n"),
		len(libFunctions), len(libProg.ErrorDecls))
	fmt.Println(cli.Colors.Info("To use in another project:"))
	fmt.Printf(cli.Colors.Info("  1. Copy %s to {libs}/%s/%s/\n"),
		outName, cfg.Authors[0], cfg.Name)
	fmt.Printf(cli.Colors.Info("  2. Add 'use lib:%s/%s@%s' to your .sk file\n"),
		cfg.Authors[0], cfg.Name, cfg.Version)
}

func printErrorReport(startTime time.Time, filePath string, sourceLines []string) {
	report := errors.ErrorReport{
		Errors:     errors.TakeErrorsList(),
		Warnings:   errors.TakeWarningsList(),
		FilePath:   filePath,
		SourceCode: sourceLines,
		TotalTime:  time.Since(startTime),
	}
	errors.PrintErrorReport(report)
}

// ============================================================
// Update checks
// ============================================================

// checkZigInBackground — тихо проверяет Zig в фоне.
func checkZigInBackground() {
	result := &zigCheck{}

	// 1. Локальный Zig
	if zigDir, err := zigInstallDir(); err == nil {
		zigPath := filepath.Join(zigDir, zigExeName())
		if _, err := os.Stat(zigPath); err == nil {
			if v, err := getZigVersion(zigPath); err == nil {
				result.Installed = v
				result.HasLocal = true
			}
		}
	}

	// 2. Zig в PATH
	if !result.HasLocal {
		if zigPath, err := exec.LookPath(zigExeName()); err == nil {
			if v, err := getZigVersion(zigPath); err == nil {
				result.Installed = v
				result.HasSystem = true
			}
		}
	}

	// 3. Последняя версия
	if v, err := fetchLatestZigVersion(); err == nil {
		result.Latest = v
	}

	zigCheckMu.Lock()
	zigCheckResult = result
	zigCheckMu.Unlock()
}

// checkSkorpionInBackground — тихо проверяет обновления Skorpion через GitHub API.
func checkSkorpionInBackground() {
	result := &skorpionCheck{
		Current: currentSkorpionVersion,
	}

	client := &http.Client{Timeout: 15 * time.Second}
	apiURL := "https://api.github.com/repos/" + skorpionRepo + "/releases/latest"

	req, err := http.NewRequest("GET", apiURL, nil)
	if err != nil {
		skorpionCheckMu.Lock()
		skorpionCheckResult = result
		skorpionCheckMu.Unlock()
		return
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Skorpion-Compiler")

	resp, err := client.Do(req)
	if err != nil {
		skorpionCheckMu.Lock()
		skorpionCheckResult = result
		skorpionCheckMu.Unlock()
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		skorpionCheckMu.Lock()
		skorpionCheckResult = result
		skorpionCheckMu.Unlock()
		return
	}

	var release struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		skorpionCheckMu.Lock()
		skorpionCheckResult = result
		skorpionCheckMu.Unlock()
		return
	}

	latest := strings.TrimPrefix(release.TagName, "v")
	result.Latest = latest

	skorpionCheckMu.Lock()
	skorpionCheckResult = result
	skorpionCheckMu.Unlock()
}

// printUpdateWarnings — выводит оба предупреждения (Zig и Skorpion), если нужно.
func printUpdateWarnings() {
	printZigWarning()
	printSkorpionWarning()
}

func printZigWarning() {
	zigCheckMu.Lock()
	r := zigCheckResult
	zigCheckMu.Unlock()

	if r == nil {
		return
	}

	var msg string

	switch {
	case !r.HasLocal && !r.HasSystem:
		msg = "Zig is not installed. Run 'skorpion setup-zig' to download it."

	case r.Latest == "":
		return

	case compareVersions(r.Installed, r.Latest) < 0:
		msg = "New Zig version available: " +
			cli.BRIGHT_WHITE + r.Latest + cli.RESET +
			cli.BRIGHT_BLACK + " (current: " + r.Installed + ")" + cli.RESET +
			" — run 'skorpion setup-zig' to update."

	default:
		return
	}

	printInfo(msg)
}

func printSkorpionWarning() {
	skorpionCheckMu.Lock()
	r := skorpionCheckResult
	skorpionCheckMu.Unlock()

	if r == nil || r.Latest == "" {
		return
	}
	if compareVersions(r.Current, r.Latest) >= 0 {
		return
	}

	msg := "New Skorpion version available: " +
		cli.BRIGHT_WHITE + r.Latest + cli.RESET +
		cli.BRIGHT_BLACK + " (current: " + r.Current + ")" + cli.RESET

	printDebug(msg)
}

// printDebug — выводит строку в стиле [ DEBUG ] <msg>.
func printDebug(msg string) {
	prefix := cli.Colors.Colorize(cli.BRIGHT_BLACK+cli.BG_BLACK, " DEBUG ")
	fmt.Printf("%s %s\n", prefix, msg)
}

// printInfo — выводит строку в стиле [ INFO ] <msg>.
func printInfo(msg string) {
	prefix := cli.Colors.Colorize(cli.BLUE+cli.BG_BLACK, " INFO ")
	fmt.Printf("%s %s\n", prefix, msg)
}

// ============================================================
// Version comparison
// ============================================================

// compareVersions — простое сравнение версий.
// Возвращает -1, если a < b; 0, если равно; 1, если a > b.
func compareVersions(a, b string) int {
	aParts := splitVersion(a)
	bParts := splitVersion(b)

	n := len(aParts)
	if len(bParts) > n {
		n = len(bParts)
	}
	for i := 0; i < n; i++ {
		var av, bv int
		if i < len(aParts) {
			av = aParts[i]
		}
		if i < len(bParts) {
			bv = bParts[i]
		}
		if av < bv {
			return -1
		}
		if av > bv {
			return 1
		}
	}
	return 0
}

// splitVersion — "0.13.0-dev.123" → [0, 13, 0]
func splitVersion(v string) []int {
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	nums := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			continue
		}
		nums = append(nums, n)
	}
	return nums
}

// ============================================================
// Zig install / download
// ============================================================

func zigInstallDir() (string, error) {
	var base string

	switch runtime.GOOS {
	case "windows":
		base = os.Getenv("LOCALAPPDATA")
		if base == "" {
			return "", fmt.Errorf("LOCALAPPDATA is not set")
		}
		return filepath.Join(base, "Skorpion", "zig"), nil
	default:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".local", "share", "skorpion", "zig"), nil
	}
}

func zigExeName() string {
	if runtime.GOOS == "windows" {
		return "zig.exe"
	}
	return "zig"
}

func getZigVersion(zigPath string) (string, error) {
	cmd := exec.Command(zigPath, "version")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// fetchLatestZigVersion — получает последнюю стабильную версию Zig с index.json.
func fetchLatestZigVersion() (string, error) {
	client := &http.Client{Timeout: 15 * time.Second}

	resp, err := client.Get("https://ziglang.org/download/index.json")
	if err != nil {
		return "", fmt.Errorf("cannot fetch index.json: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return "", fmt.Errorf("index.json: HTTP %d", resp.StatusCode)
	}

	var index map[string]map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&index); err != nil {
		return "", fmt.Errorf("cannot parse index.json: %w", err)
	}

	var versions []string
	for key := range index {
		if key == "master" {
			continue
		}
		if strings.Contains(key, "-") {
			continue
		}
		if len(key) == 0 || key[0] < '0' || key[0] > '9' {
			continue
		}
		versions = append(versions, key)
	}

	if len(versions) == 0 {
		return "", fmt.Errorf("no stable versions in index.json")
	}

	sort.Slice(versions, func(i, j int) bool {
		return compareVersions(versions[i], versions[j]) < 0
	})

	return versions[len(versions)-1], nil
}

// zigDownloadURLFor — возвращает URL архива для указанной версии под текущую ОС/архитектуру.
func zigDownloadURLFor(version string) (string, error) {
	client := &http.Client{Timeout: 15 * time.Second}

	resp, err := client.Get("https://ziglang.org/download/index.json")
	if err != nil {
		return "", fmt.Errorf("cannot fetch index.json: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return "", fmt.Errorf("index.json: HTTP %d", resp.StatusCode)
	}

	var index map[string]map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&index); err != nil {
		return "", fmt.Errorf("cannot parse index.json: %w", err)
	}

	versionData, ok := index[version]
	if !ok {
		return "", fmt.Errorf("version %s not found in index.json", version)
	}

	platformKey := zigPlatformKey()

	filesRaw, ok := versionData[platformKey]
	if !ok {
		return "", fmt.Errorf("platform %s not found for version %s", platformKey, version)
	}

	files, ok := filesRaw.(map[string]interface{})
	if !ok {
		return "", fmt.Errorf("invalid files entry for %s", platformKey)
	}

	tarballRaw, ok := files["tarball"]
	if !ok {
		return "", fmt.Errorf("no tarball for %s", platformKey)
	}

	tarball, ok := tarballRaw.(string)
	if !ok {
		return "", fmt.Errorf("tarball is not a string")
	}

	return tarball, nil
}

func zigPlatformKey() string {
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x86_64"
	case "arm64":
		arch = "aarch64"
	case "386":
		arch = "x86"
	}

	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}

	return arch + "-" + osName
}

func fetchMirrorList() []string {
	client := &http.Client{Timeout: 15 * time.Second}

	resp, err := client.Get("https://ziglang.org/download/community-mirrors.txt")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil
	}

	var mirrors []string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			mirrors = append(mirrors, line)
		}
	}
	if err := scanner.Err(); err != nil {
	}
	return mirrors
}

// downloadZigWithFallback — пробует официальный сайт, потом зеркала.
func downloadZigWithFallback(targetDir, version string) error {
	officialURL, err := zigDownloadURLFor(version)
	if err != nil {
		return fmt.Errorf("cannot determine download URL: %w", err)
	}

	candidates := []string{officialURL}

	mirrors := fetchMirrorList()
	if len(mirrors) > 0 {
		rand.Seed(time.Now().UnixNano())
		rand.Shuffle(len(mirrors), func(i, j int) {
			mirrors[i], mirrors[j] = mirrors[j], mirrors[i]
		})

		u, err := url.Parse(officialURL)
		if err != nil {
			return fmt.Errorf("cannot parse URL: %w", err)
		}
		path := u.Path

		for _, m := range mirrors {
			m = strings.TrimRight(m, "/")
			candidates = append(candidates, m+path)
		}
	}

	var lastErr error

	for i, downloadURL := range candidates {
		fmt.Printf("  [%d/%d] %s\n", i+1, len(candidates), downloadURL)

		tmpFile, err := os.CreateTemp("", "zig-*"+zigArchiveExt())
		if err != nil {
			return err
		}
		tmpPath := tmpFile.Name()
		tmpFile.Close()

		err = downloadWithProgress(downloadURL, tmpPath)
		if err != nil {
			os.Remove(tmpPath)
			lastErr = err
			fmt.Printf("    failed: %v\n", err)
			continue
		}

		if err := os.RemoveAll(targetDir); err != nil {
			os.Remove(tmpPath)
			return err
		}
		if err := os.MkdirAll(targetDir, 0755); err != nil {
			os.Remove(tmpPath)
			return err
		}

		fmt.Println("  Extracting...")
		if err := extractArchive(tmpPath, targetDir); err != nil {
			os.Remove(tmpPath)
			lastErr = err
			fmt.Printf("    extract failed: %v\n", err)
			continue
		}

		os.Remove(tmpPath)
		return nil
	}

	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("no working mirrors found")
}

func zigArchiveExt() string {
	if runtime.GOOS == "windows" {
		return ".zip"
	}
	return ".tar.xz"
}

func extractArchive(archive, targetDir string) error {
	switch {
	case strings.HasSuffix(archive, ".zip"):
		return extractZip(archive, targetDir)
	case strings.HasSuffix(archive, ".tar.xz"):
		return extractTarXz(archive, targetDir)
	}
	return fmt.Errorf("unknown archive format: %s", archive)
}

func extractZip(archive, targetDir string) error {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()

	var rootPrefix string
	if len(r.File) > 0 {
		rootPrefix = strings.SplitN(r.File[0].Name, "/", 2)[0] + "/"
	}

	for _, f := range r.File {
		name := strings.TrimPrefix(f.Name, rootPrefix)
		if name == "" {
			continue
		}
		outPath := filepath.Join(targetDir, name)

		if f.FileInfo().IsDir() {
			os.MkdirAll(outPath, 0755)
			continue
		}

		os.MkdirAll(filepath.Dir(outPath), 0755)
		out, err := os.OpenFile(outPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, f.Mode())
		if err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			out.Close()
			return err
		}
		_, err = io.Copy(out, rc)
		rc.Close()
		out.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func extractTarXz(archive, targetDir string) error {
	cmd := exec.Command("tar", "-xJf", archive, "-C", targetDir, "--strip-components=1")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// ============================================================
// AST printing (без изменений)
// ============================================================

func printAST(node front.Node, indent int) {
	prefix := ""
	for i := 0; i < indent; i++ {
		prefix += "  "
	}

	switch n := node.(type) {
	case *front.Program:
		fmt.Println(prefix + cli.Colors.Bold("Program"))
		for _, imp := range n.Imports {
			printAST(imp, indent+1)
		}
		for _, errDecl := range n.ErrorDecls {
			printAST(errDecl, indent+1)
		}
		for _, fn := range n.Functions {
			printAST(fn, indent+1)
		}

	case *front.ErrorDecl:
		fmt.Printf("%s%s %s", prefix,
			cli.Colors.Magenta("ErrorDecl"),
			cli.Colors.Bold(n.Name))
		fmt.Printf(" = %s", n.Parent)
		fmt.Println()
		for _, field := range n.Fields {
			defStr := ""
			if field.DefaultValue != nil {
				if num, ok := field.DefaultValue.(*front.Number); ok {
					defStr = "[" + num.Value + "]"
				} else if str, ok := field.DefaultValue.(*front.String); ok {
					defStr = `["` + str.Value + `"]`
				} else {
					defStr = "[...]"
				}
			}
			fmt.Printf("%s  %s: %s%s\n", prefix,
				cli.Colors.Cyan(field.Name),
				field.Type,
				defStr)
		}

	case *front.TryStmt:
		fmt.Println(prefix + cli.Colors.Yellow("Try"))
		if n.Body != nil {
			printAST(n.Body, indent+1)
		}
		for _, clause := range n.Catches {
			fmt.Println(prefix + cli.Colors.Yellow("Catch"))
			if clause.TypeName != "" {
				fmt.Printf("%s  Type: %s\n", prefix, cli.Colors.Cyan(clause.TypeName))
			}
			if clause.VarName != "" {
				fmt.Printf("%s  As: %s\n", prefix, cli.Colors.Green(clause.VarName))
			}
			if clause.Body != nil {
				printAST(clause.Body, indent+1)
			}
		}

	case *front.ThrowStmt:
		fmt.Println(prefix + cli.Colors.Red("Throw"))
		if n.Expr != nil {
			printAST(n.Expr, indent+1)
		}

	case *front.ErrorInstance:
		fmt.Printf("%s%s %s\n", prefix,
			cli.Colors.Magenta("ErrorInstance"),
			cli.Colors.Bold(n.TypeName))
		for name, value := range n.Fields {
			fmt.Printf("%s  %s:\n", prefix, cli.Colors.Cyan(name))
			printAST(value, indent+2)
		}

	case *front.FieldAccess:
		fmt.Printf("%s%s %s.%s\n", prefix,
			cli.Colors.Cyan("FieldAccess"),
			n.Object,
			n.Field)

	case *front.Import:
		alias := n.Alias
		if alias == "" {
			alias = "none"
		}
		allStr := ""
		if n.All {
			allStr = " (all)"
		}
		fmt.Printf("%s%s %s (alias: %s)%s\n", prefix, cli.Colors.Cyan("Import"), n.Path, alias, allStr)

	case *front.Function:
		exportStr := ""
		if !n.IsExport {
			exportStr = cli.Colors.Dim(" (non-exportable)")
		}
		fmt.Printf("%s%s %s(%s) -> %s%s\n", prefix,
			cli.Colors.Yellow("Function"),
			cli.Colors.Bold(n.Name),
			formatParams(n.Params),
			n.ReturnType,
			exportStr)
		if n.Body != nil {
			printAST(n.Body, indent+1)
		}

	case *front.Block:
		fmt.Println(prefix + cli.Colors.Dim("{ Block }"))
		for _, stmt := range n.Statements {
			printAST(stmt, indent+1)
		}

	case *front.VarDecl:
		initStr := ""
		if n.Expr != nil {
			initStr = " = "
			if num, ok := n.Expr.(*front.Number); ok {
				initStr += num.Value
			} else if str, ok := n.Expr.(*front.String); ok {
				initStr += `"` + str.Value + `"`
			} else {
				initStr += "..."
			}
		}
		fmt.Printf("%s%s %s %s%s\n", prefix,
			cli.Colors.Magenta("Var"),
			n.Type,
			n.Name,
			initStr)

	case *front.Assign:
		exprStr := "..."
		if n.Expr != nil {
			if num, ok := n.Expr.(*front.Number); ok {
				exprStr = num.Value
			} else if str, ok := n.Expr.(*front.String); ok {
				exprStr = `"` + str.Value + `"`
			}
		}
		fmt.Printf("%s%s %s = %s\n", prefix,
			cli.Colors.Magenta("Assign"),
			n.Name,
			exprStr)

	case *front.BreakStmt:
		fmt.Println(prefix + cli.Colors.Yellow("Break"))

	case *front.ContinueStmt:
		fmt.Println(prefix + cli.Colors.Yellow("Continue"))

	case *front.DoWhileStmt:
		fmt.Println(prefix + cli.Colors.Yellow("DoWhile"))
		if n.Body != nil {
			printAST(n.Body, indent+1)
		}
		fmt.Println(prefix + cli.Colors.Dim("While:"))
		if n.Condition != nil {
			printAST(n.Condition, indent+1)
		}

	case *front.RangeExpr:
		fmt.Printf("%s%s\n", prefix, cli.Colors.Cyan("RangeExpr"))

	case *front.CallRangeExpr:
		fmt.Printf("%s%s %s(...)\n", prefix, cli.Colors.Cyan("CallRange"), n.Name)

	case *front.BinaryExpr:
		leftStr := "..."
		rightStr := "..."
		if num, ok := n.Left.(*front.Number); ok {
			leftStr = num.Value
		}
		if num, ok := n.Right.(*front.Number); ok {
			rightStr = num.Value
		}
		fmt.Printf("%s%s %s %s %s\n", prefix,
			cli.Colors.Cyan("Binary"),
			leftStr,
			cli.Colors.Bold(n.Op),
			rightStr)

	case *front.ReturnStmt:
		exprStr := ""
		if n.Expr != nil {
			if num, ok := n.Expr.(*front.Number); ok {
				exprStr = " " + num.Value
			}
		}
		fmt.Printf("%s%s%s\n", prefix,
			cli.Colors.Yellow("Return"),
			exprStr)

	case *front.IfStmt:
		fmt.Println(prefix + cli.Colors.Yellow("If"))
		if n.Then != nil {
			printAST(n.Then, indent+1)
		}
		for _, elsif := range n.Elsifs {
			fmt.Println(prefix + cli.Colors.Yellow("Elsif"))
			if elsif.Then != nil {
				printAST(elsif.Then, indent+1)
			}
		}
		if n.Else != nil {
			fmt.Println(prefix + cli.Colors.Dim("Else:"))
			printAST(n.Else, indent+1)
		}

	case *front.WhileStmt:
		fmt.Println(prefix + cli.Colors.Yellow("While"))
		if n.Body != nil {
			printAST(n.Body, indent+1)
		}

	case *front.ForInStmt:
		fmt.Printf("%s%s %s %s in ...\n", prefix,
			cli.Colors.Yellow("ForIn"),
			n.VarType,
			n.VarName)
		if n.Iterable != nil {
			printAST(n.Iterable, indent+1)
		}
		if n.Body != nil {
			printAST(n.Body, indent+1)
		}

	case *front.IknowIdoBlock:
		fmt.Println(prefix + cli.Colors.Magenta("IknowIdo"))
		if n.Body != nil {
			printAST(n.Body, indent+1)
		}

	case *front.CaseStmt:
		fmt.Println(prefix + cli.Colors.Yellow("Case"))
		for _, branch := range n.Branches {
			fmt.Printf("%s  Patterns: ", prefix)
			for i, pat := range branch.Patterns {
				if i > 0 {
					fmt.Print(", ")
				}
				printAST(pat, 0)
			}
			if branch.Body != nil {
				printAST(branch.Body, indent+2)
			}
		}
		if n.Default != nil {
			fmt.Println(prefix + cli.Colors.Yellow("  Default:"))
			printAST(n.Default, indent+2)
		}

	case *front.Number:
		fmt.Printf("%s%s %s\n", prefix,
			cli.Colors.Green("Number"),
			n.Value)

	case *front.String:
		fmt.Printf("%s%s \"%s\"\n", prefix,
			cli.Colors.Green("String"),
			n.Value)

	case *front.Ident:
		fmt.Printf("%s%s %s\n", prefix,
			cli.Colors.Green("Ident"),
			n.Name)

	case *front.CallExpr:
		argsStr := ""
		for i, arg := range n.Args {
			if i > 0 {
				argsStr += ", "
			}
			if num, ok := arg.(*front.Number); ok {
				argsStr += num.Value
			} else if str, ok := arg.(*front.String); ok {
				argsStr += `"` + str.Value + `"`
			} else {
				argsStr += "..."
			}
		}
		fmt.Printf("%s%s %s(%s)\n", prefix,
			cli.Colors.Cyan("Call"),
			n.Name,
			argsStr)

	default:
		fmt.Printf("%s%s\n", prefix, cli.Colors.Dim("Unknown node"))
	}
}

func formatParams(params []*front.Param) string {
	if len(params) == 0 {
		return ""
	}
	result := ""
	for i, p := range params {
		if i > 0 {
			result += ", "
		}
		result += p.Type + " " + p.Name
	}
	return result
}

// ============================================================
// Help & version
// ============================================================

func printHelp() {
	fmt.Println(cli.Colors.Bold("Skorpion Compiler v" + currentSkorpionVersion))
	fmt.Println(cli.Colors.Dim("Copyrights. (c) 2026 iamtowvee"))
	fmt.Println()
	fmt.Println(cli.Colors.Bold("USAGE:"))
	fmt.Println("  skorpion <COMMAND> [OPTIONS]")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("COMMANDS:"))
	fmt.Println("  build                 Build project from current directory")
	fmt.Println("  build --path=\"DIR\"    Build project from specified directory")
	fmt.Println("  test                  Run tests")
	fmt.Println("  build-lib             Build library (.sklib) from current directory")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("PACKAGING:"))
	fmt.Println("  pack                           Build a .skpkg from the built .sklib + shifting files")
	fmt.Println("  pack --out=DIR                 Write the .skpkg to DIR (default: buildOutPath)")
	fmt.Println(`  put -lib="file.skpkg"          Install a package into this project`)
	fmt.Println("  put --force                    Overwrite existing files without asking")
	fmt.Println("  put --allow-foreign            Allow non-standard files without asking")
	fmt.Println("  --dry-run                      Show what pack/put would do")
	fmt.Println()
	fmt.Println(cli.Colors.Dim("  manifest.spc: shifting[\"depends.skd\"]"))
	fmt.Println(cli.Colors.Dim(`  depends.skd:  "deps/some.h" -> "%buildOutPath/";`))
	fmt.Println(cli.Colors.Dim("  variables:    %name %version %buildOutPath %testOutPath %libs"))
	fmt.Println()
	fmt.Println(cli.Colors.Bold("WINDOWS PROFILE MANAGEMENT:"))
	fmt.Println("  add-win-profile NAME : PATH    Add new Windows compiler profile")
	fmt.Println("  edit-win-profile NAME : PATH   Edit existing Windows compiler profile")
	fmt.Println("  set-win-profile NAME           Set current Windows compiler profile")
	fmt.Println("  del-win-profile NAME           Delete Windows compiler profile")
	fmt.Println("  --win-profile-list             List all Windows compiler profiles")
	fmt.Println("  --current-win-profile          Show current Windows compiler profile")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("LINUX PROFILE MANAGEMENT:"))
	fmt.Println("  add-linux-profile NAME : PATH    Add new Linux compiler profile")
	fmt.Println("  edit-linux-profile NAME : PATH   Edit existing Linux compiler profile")
	fmt.Println("  set-linux-profile NAME           Set current Linux compiler profile")
	fmt.Println("  del-linux-profile NAME           Delete Linux compiler profile")
	fmt.Println("  --linux-profile-list             List all Linux compiler profiles")
	fmt.Println("  --current-linux-profile          Show current Linux compiler profile")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("SETTINGS:"))
	fmt.Println("  color [true|false|toggle]  Enable/disable colors")
	fmt.Println("  updates [true|false|toggle] Enable/disable update checks")
	fmt.Println("  --colors                   Show current color setting")
	fmt.Println("  --updates                  Show current update setting")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("BUILD OPTIONS:"))
	fmt.Println("  --no-optimize, -N         Skip optimization")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("UPDATE CHECKS:"))
	fmt.Println("  --noCheckZigUpdates       Disable background check for Zig updates")
	fmt.Println("  --noCheckUpdates          Disable background check for Skorpion updates")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("DEBUG OPTIONS:"))
	fmt.Println("  --uncolored               Disable all colors")
	fmt.Println("  --save-c                  Save generated C code")
	fmt.Println("  --ast                     Print AST")
	fmt.Println("  --tokens                  Print tokens")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("OTHER:"))
	fmt.Println("  --help, -h                Show this help")
	fmt.Println("  --version, -v             Show version")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("TOOLCHAIN:"))
	fmt.Println("  setup-zig             Download and install Zig (C backend)")
	fmt.Println("  setup-zig --force     Re-download Zig even if already installed")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("LOG OPTIONS:"))
	fmt.Println("  --log-dir=DIR             Write log to DIR (deleted on success)")
	fmt.Println("  --local-log               Write log to <project>/logs/ (deleted on success)")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("CACHE MANAGEMENT:"))
	fmt.Println("  clear-cache [options]     Remove ALL Skorpion cache (logs, zig, profiles)")
	fmt.Println("  clear-local [options]     Remove logs for the current project only")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("CLEAR-CACHE OPTIONS:"))
	fmt.Println("  --logs-only               Remove only logs, keep zig and profiles")
	fmt.Println("  --dry-run                 Show what would be removed")
	fmt.Println("  --yes, -y                 Don't ask for confirmation")
	fmt.Println()
	fmt.Println(cli.Colors.Bold("CLEAR-LOCAL OPTIONS:"))
	fmt.Println("  --project=DIR             Project directory (default: .)")
	fmt.Println("  --all                     Remove <project>/logs/ entirely")
	fmt.Println("  --dry-run                 Show what would be removed")
	fmt.Println("  --yes, -y                 Don't ask for confirmation")
}

func printVersion() {
	fmt.Println(cli.Colors.Bold("Skorpion Compiler v" + currentSkorpionVersion))
	fmt.Println(cli.Colors.Dim("Copyrights. (c) 2026 iamtowvee"))
	fmt.Println(cli.Colors.Dim("Distributed under MIT License"))
}

// appendUnique добавляет элементы, пропуская дубликаты.
func appendUnique(base []string, extra ...string) []string {
	seen := make(map[string]bool, len(base))
	for _, s := range base {
		seen[s] = true
	}
	for _, s := range extra {
		if !seen[s] {
			base = append(base, s)
			seen[s] = true
		}
	}
	return base
}

// collectLibraryCCFlags читает ccflags.json из всех установленных библиотек.
func collectLibraryCCFlags(projectPath string, cfg *front.Config) (linux, windows, darwin []string) {
	libsRoot := cfg.LibsDir
	if strings.TrimSpace(libsRoot) == "" {
		libsRoot = "libs/"
	}
	if !filepath.IsAbs(libsRoot) {
		libsRoot = filepath.Join(projectPath, libsRoot)
	}

	entries, err := os.ReadDir(libsRoot)
	if err != nil {
		return nil, nil, nil
	}

	for _, authorDir := range entries {
		if !authorDir.IsDir() {
			continue
		}
		authorPath := filepath.Join(libsRoot, authorDir.Name())
		nameEntries, err := os.ReadDir(authorPath)
		if err != nil {
			continue
		}
		for _, nameDir := range nameEntries {
			if !nameDir.IsDir() {
				continue
			}
			ccflagsPath := filepath.Join(authorPath, nameDir.Name(), skpkg.CCFlagsFileName)
			c, err := skpkg.ReadCCFlags(ccflagsPath)
			if err != nil {
				continue
			}
			linux = appendUnique(linux, c.Linux...)
			windows = appendUnique(windows, c.Windows...)
			darwin = appendUnique(darwin, c.Darwin...)
		}
	}
	return linux, windows, darwin
}

// ============================================================
// pack / put
// ============================================================

// skpkgConfirm — мост между skpkg и интерактивным confirm().
// Перезапись подтверждается глобальным --yes, нестандартные файлы — нет:
// молчаливая установка exe/dll в CI недопустима.
func skpkgConfirm(kind skpkg.ConfirmKind, question string, details []string, defaultYes bool) bool {
	for _, d := range details {
		switch {
		case kind == skpkg.ConfirmForeignFiles && isDangerFile(d):
			fmt.Printf("  %s %s\n", cli.BRIGHT_RED+cli.BG_BLACK+" DANGER "+cli.RESET, d)
		case kind == skpkg.ConfirmForeignFiles:
			fmt.Printf("  %s %s\n", cli.BG_BLACK+cli.YELLOW+" WARN "+cli.RESET, d)
		default:
			fmt.Printf("  %s %s\n", cli.Colors.Warning("!"), d)
		}
	}
	if kind == skpkg.ConfirmOverwrite && assumeYes {
		return true
	}
	return confirm(question, defaultYes)
}

// isDangerFile — true, если расширение не из списков WARN/STANDARD.
func isDangerFile(name string) bool {
	return skpkg.ClassifyExtension(name) == skpkg.ExtDanger
}

func handlePack(projectPath string, args []string) bool {
	outDir := ""
	for _, a := range args {
		if strings.HasPrefix(a, "--out=") {
			outDir = strings.TrimPrefix(a, "--out=")
			continue
		}
		fmt.Println(cli.Colors.Error("Unknown option for 'pack': " + a))
		fmt.Println(cli.Colors.Warning("Usage: skorpion pack [--out=DIR] [--dry-run]"))
		return false
	}

	result, err := skpkg.Pack(skpkg.PackOptions{
		ProjectDir: projectPath,
		OutputDir:  outDir,
		DryRun:     dryRun,
		Log:        func(s string) { fmt.Println(cli.Colors.Info(s)) },
	})
	if err != nil {
		fmt.Println(cli.Colors.Error("Error:"), err)
		return false
	}

	for _, f := range result.Foreign {
		fmt.Println(fmt.Sprintf("%s Non-standard file in package:%s "+f, cli.BG_BLACK+cli.YELLOW+" WARN "+cli.RESET+cli.YELLOW, cli.RESET))
	}
	for _, f := range result.Dangerous {
		fmt.Println(fmt.Sprintf("%s Non-standard file in package:%s "+f, cli.BRIGHT_RED+cli.BG_BLACK+" DANGER "+cli.RESET+cli.BRIGHT_RED, cli.RESET))
	}

	if dryRun {
		fmt.Printf(cli.Colors.Info("Would create: %s (%d extra file(s), %s)\n"),
			result.PackagePath, result.Files, humanSize(result.Bytes))
		fmt.Println(cli.Colors.Warning("Dry run — nothing was written."))
		return true
	}

	fmt.Printf(cli.Colors.Success("Package created: %s\n"), result.PackagePath)
	fmt.Printf(cli.Colors.Info("Library: %s | extra files: %d | %s\n"),
		result.LibraryPath, result.Files, humanSize(result.Bytes))
	return true
}

func handlePut(projectPath string, args []string) bool {
	const usage = `Usage: skorpion put -lib="file.skpkg" [--force] [--allow-foreign] [--dry-run] [--yes]`

	pkg := ""
	force := false
	allowForeign := false

	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "-lib="):
			pkg = strings.TrimPrefix(a, "-lib=")
		case strings.HasPrefix(a, "--lib="):
			pkg = strings.TrimPrefix(a, "--lib=")
		case a == "--force":
			force = true
		case a == "--allow-foreign":
			allowForeign = true
		case strings.HasPrefix(a, "-"):
			fmt.Println(cli.Colors.Error("Unknown option for 'put': " + a))
			fmt.Println(cli.Colors.Warning(usage))
			return false
		default:
			if pkg != "" {
				fmt.Println(cli.Colors.Error("Only one package can be installed at a time"))
				fmt.Println(cli.Colors.Warning(usage))
				return false
			}
			pkg = a
		}
	}
	pkg = strings.Trim(strings.TrimSpace(pkg), `"'`)

	result, err := skpkg.Install(skpkg.InstallOptions{
		ProjectDir:   projectPath,
		PackagePath:  pkg,
		AllowForeign: allowForeign,
		Force:        force,
		DryRun:       dryRun,
		Confirm:      skpkgConfirm,
		Log:          func(s string) { fmt.Println(cli.Colors.Info(s)) },
	})
	if err != nil {
		if err == skpkg.ErrDeclined {
			fmt.Println(cli.Colors.Info("Cancelled."))
			return true
		}
		fmt.Println(cli.Colors.Error("Error:"), err)
		return false
	}

	if dryRun {
		fmt.Println(cli.Colors.Bold("Would install:"))
		for _, p := range result.Installed {
			fmt.Printf("  %s %s\n", cli.Colors.Green("+"), p)
		}
		for _, p := range result.Skipped {
			fmt.Printf("  %s %s (identical, skipped)\n", cli.Colors.Dim("="), p)
		}
		fmt.Println(cli.Colors.Warning("Dry run — nothing was written."))
		return true
	}

	for _, p := range result.Installed {
		fmt.Printf("  %s %s\n", cli.Colors.Green("+"), p)
	}
	for _, p := range result.Skipped {
		fmt.Printf("  %s %s (identical, skipped)\n", cli.Colors.Dim("="), p)
	}

	fmt.Printf(cli.Colors.Success("Installed %s/%s@%s\n"),
		result.Author, result.Name, result.Version)
	fmt.Printf(cli.Colors.Info("Library: %s\n"), result.LibraryPath)
	if result.CCFlagsPath != "" {
		fmt.Printf(cli.Colors.Info("Compiler flags: %s\n"), result.CCFlagsPath)
	}
	fmt.Printf(cli.Colors.Info("Import it with: use lib:%s/%s@%s\n"),
		result.Author, result.Name, result.Version)

	for _, dep := range result.Dependencies {
		fmt.Println(cli.Colors.Warning("Dependency not installed automatically: " + dep))
	}
	return true
}

// collectUsedImports — подмножество импортов программы, которые реально
// используются её функциями/глобалами.
func collectUsedImports(prog *front.Program, im *front.ImportManager) []*front.Import {
	usedPaths := collectUsedImportPaths(prog, im)
	result := []*front.Import{}
	for _, imp := range prog.Imports {
		if usedPaths[imp.Path] {
			result = append(result, imp)
		}
	}
	return result
}

// collectUsedImportPaths — обход AST: собирает пути импортов, на которые
// ссылаются функции и глобалы программы.
//   - "alias.fn(...)" / "alias.field"  → по алиасу/имени модуля;
//   - голые вызовы/идентификаторы из #-импортов → по имени функции/глобала.
func collectUsedImportPaths(prog *front.Program, im *front.ImportManager) map[string]bool {
	used := make(map[string]bool)

	// квалификатор (алиас или имя модуля) -> путь импорта
	qualToPath := make(map[string]string)
	for _, imp := range prog.Imports {
		qual := imp.Alias
		if qual == "" {
			qual = front.GetModuleName(imp.Path)
		}
		qualToPath[qual] = imp.Path
	}

	// голые имена (из #-импортов): имя функции/глобала -> путь импорта
	nameToPath := make(map[string]string)
	if im != nil {
		for _, imp := range prog.Imports {
			if !imp.All {
				continue
			}
			mod := im.GetLoadedModule(imp.Path)
			if mod == nil {
				continue
			}
			for _, fn := range mod.Functions {
				if fn.IsExport {
					nameToPath[fn.Name] = imp.Path
				}
			}
			for _, gv := range mod.GlobalVars {
				if gv.IsExport {
					nameToPath[gv.Name] = imp.Path
				}
			}
		}
	}

	var walk func(n front.Node)
	walk = func(n front.Node) {
		if n == nil {
			return
		}
		switch x := n.(type) {
		case *front.CallExpr:
			qual := x.Receiver
			if qual == "" && strings.Contains(x.Name, ".") {
				qual = x.Name[:strings.Index(x.Name, ".")]
			}
			if qual != "" {
				if p, ok := qualToPath[qual]; ok {
					used[p] = true
				}
			} else if p, ok := nameToPath[x.Name]; ok {
				used[p] = true
			}
			for _, a := range x.Args {
				walk(a)
			}
			walk(x.ReceiverNode)
		case *front.FieldAccess:
			if p, ok := qualToPath[x.Object]; ok {
				used[p] = true
			}
		case *front.Ident:
			if p, ok := nameToPath[x.Name]; ok {
				used[p] = true
			}
		case *front.Block:
			for _, s := range x.Statements {
				walk(s)
			}
		case *front.IfStmt:
			walk(x.Condition)
			walk(x.Then)
			for _, e := range x.Elsifs {
				walk(e)
			}
			walk(x.Else)
		case *front.Elsif:
			walk(x.Condition)
			walk(x.Then)
		case *front.WhileStmt:
			walk(x.Condition)
			walk(x.Body)
		case *front.DoWhileStmt:
			walk(x.Body)
			walk(x.Condition)
		case *front.ForInStmt:
			walk(x.Iterable)
			walk(x.Body)
		case *front.CaseStmt:
			walk(x.Value)
			for _, b := range x.Branches {
				walk(b)
			}
			walk(x.Default)
		case *front.CaseBranch:
			for _, p := range x.Patterns {
				walk(p)
			}
			walk(x.Body)
		case *front.ReturnStmt:
			walk(x.Expr)
		case *front.VarDecl:
			walk(x.Expr)
		case *front.Assign:
			walk(x.Index)
			walk(x.Expr)
		case *front.BinaryExpr:
			walk(x.Left)
			walk(x.Right)
		case *front.UnaryExpr:
			walk(x.Expr)
		case *front.TernaryExpr:
			walk(x.Condition)
			walk(x.Then)
			walk(x.Else)
		case *front.AwaitExpr:
			walk(x.Expr)
		case *front.ArrayLiteral:
			for _, e := range x.Elements {
				walk(e)
			}
		case *front.DictLiteral:
			for _, e := range x.Elements {
				walk(e.Value)
			}
		case *front.DictIndex:
			walk(x.Key)
		case *front.ArrayIndex:
			walk(x.Index)
		case *front.ArrayAdd:
			walk(x.Elem)
		case *front.CallRangeExpr:
			if x.Range != nil {
				walk(x.Range.Start)
				walk(x.Range.End)
			}
			for _, e := range x.Extra {
				walk(e)
			}
		case *front.RangeExpr:
			walk(x.Start)
			walk(x.End)
		case *front.ThrowStmt:
			walk(x.Expr)
		case *front.TryStmt:
			walk(x.Body)
			for _, c := range x.Catches {
				walk(c.Body)
			}
		case *front.ErrorInstance:
			for _, v := range x.Fields {
				walk(v)
			}
		case *front.FormatExpr:
			walk(x.Expr)
		case *front.TypeOf:
			walk(x.Expr)
		case *front.DeferStmt:
			walk(x.CallExpr)
		case *front.IknowIdoBlock:
			walk(x.Body)
		}
	}

	for _, fn := range prog.Functions {
		walk(fn.Body)
	}
	for _, gv := range prog.GlobalVars {
		walk(gv.Expr)
	}
	return used
}
