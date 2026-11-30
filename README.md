<p align="center">
  <img src=".resdocs/banner.png" alt="SKORPION" width="60%">
  <br>
  <img src="https://img.shields.io/badge/LICENSE-MIT-green?style=for-the-badge" alt="LICENSE"> <img src="https://img.shields.io/badge/LICENSE-APACHE--2.0-orange?style=for-the-badge" alt="LICENSE"> <img src="https://img.shields.io/badge/STABLE_RELEASE-NO-red?style=for-the-badge" alt="RELEASED">
</p>

# Skorpion

High-level native-compiled programming language with static types.

## INSTALLATION

1. Download the latest release from [Releases](https://github.com/skorpion-language/skorpion/releases).
2. Extract the archive.
3. Add `bin/` to your `PATH`.
4. Run `skorpion --version` to verify.

## EXAMPLE

```skorpion
use std/io

void main(arr args) {
    io.sendln("Hello, Skorpion!")
}
```

More examples here: [examples/](./examples/).

## CLI

Use `skorpion --help` for the full command list.

```
Skorpion Compiler v<version>
Copyright (c) 2026 iamtowvee

USAGE:
  skorpion <COMMAND> [OPTIONS]

COMMANDS:
  build                 Build project from current directory
  build --path="DIR"    Build project from specified directory
  test                  Run tests
  build-lib             Build library (.sklib) from current directory

PACKAGING:
  pack                           Build a .skpkg from the built .sklib + shifting files
  pack --out=DIR                 Write the .skpkg to DIR (default: buildOutPath)
  put -lib="file.skpkg"          Install a package into this project
  put --force                    Overwrite existing files without asking
  put --allow-foreign            Allow non-standard files without asking
  --dry-run                      Show what pack/put would do

WINDOWS PROFILE MANAGEMENT:
  add-win-profile NAME : PATH    Add new Windows compiler profile
  edit-win-profile NAME : PATH   Edit existing Windows compiler profile
  set-win-profile NAME           Set current Windows compiler profile
  del-win-profile NAME           Delete Windows compiler profile
  --win-profile-list             List all Windows compiler profiles
  --current-win-profile          Show current Windows compiler profile

LINUX PROFILE MANAGEMENT:
  add-linux-profile NAME : PATH    Add new Linux compiler profile
  edit-linux-profile NAME : PATH   Edit existing Linux compiler profile
  set-linux-profile NAME           Set current Linux compiler profile
  del-linux-profile NAME           Delete Linux compiler profile
  --linux-profile-list             List all Linux compiler profiles
  --current-linux-profile          Show current Linux compiler profile

SETTINGS:
  color [true|false|toggle]  Enable/disable colors
  updates [true|false|toggle] Enable/disable update checks
  --colors                   Show current color setting
  --updates                  Show current update setting

BUILD OPTIONS:
  --no-optimize, -N         Skip optimization

UPDATE CHECKS:
  --noCheckZigUpdates       Disable background check for Zig updates
  --noCheckUpdates          Disable background check for Skorpion updates

DEBUG OPTIONS:
  --uncolored               Disable all colors
  --save-c                  Save generated C code
  --ast                     Print AST
  --tokens                  Print tokens

OTHER:
  --help, -h                Show this help
  --version, -v             Show version

TOOLCHAIN:
  setup-zig             Download and install Zig (C backend)
  setup-zig --force     Re-download Zig even if already installed

LOG OPTIONS:
  --log-dir=DIR             Write log to DIR (deleted on success)
  --local-log               Write log to <project>/logs/ (deleted on success)

CACHE MANAGEMENT:
  clear-cache [options]     Remove ALL Skorpion cache (logs, zig, profiles)
  clear-local [options]     Remove logs for the current project only

CLEAR-CACHE OPTIONS:
  --logs-only               Remove only logs, keep zig and profiles
  --dry-run                 Show what would be removed
  --yes, -y                 Don't ask for confirmation

CLEAR-LOCAL OPTIONS:
  --project=DIR             Project directory (default: .)
  --all                     Remove <project>/logs/ entirely
  --dry-run                 Show what would be removed
  --yes, -y                 Don't ask for confirmation
```

## STANDARDS

**SNAR** (Skorpion Norms And Rules) is the Skorpion language standard. See [SNAR](https://github.com/skorpion-language/snar).

## BUILD FROM SOURCE

1. Clone the repository.
2. Install Go *(1.27.0+ recommended)*.
3. Run `go build -o bin/skorpion.exe .` (Windows) or `go build -o bin/skorpion .` (Linux/macOS).
4. Done.

## EXTENSIONS

- [Visual Studio Code Extension](https://github.com/skorpion-language/sk-vsce)
- [Notepad++ Extension](https://github.com/skorpion-language/sk-nppe)

## LICENSE

This project is licensed under the MIT License. See [LICENSE](LICENSE) for details.

Alternatively, you may use the [Apache License 2.0](APACHE-2.0%20LICENSE) (APACHE-2.0 NOTICE FILE IS OPTIONAL).

## CONTRIBUTING

1. Fork the repo.
2. Create a feature branch (`git checkout -b feature/amazing`).
3. Commit your changes (`git commit -am 'Add amazing feature'`).
4. Push to the branch (`git push origin feature/amazing`).
5. Open a Pull Request.
