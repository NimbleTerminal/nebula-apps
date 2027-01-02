// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"bytes"
	"context"
	"fmt"
	"image/color"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	lua "github.com/yuin/gopher-lua"
)

// LibraryConfig configures a confined parametric Lua CAD module library
// (modeled on ds4-go/workspacetool's *os.Root confinement and edit/search semantics).
type LibraryConfig struct {
	// Root is the host directory holding `<module>.lua` parametric libraries.
	// When empty, only built-in `std.*` modules (and optional in-memory modules)
	// are available and no host filesystem access is performed.
	Root string

	// AllowWrite permits creating and editing `.lua` modules inside Root (or memory).
	AllowWrite bool

	// MemoryOnly stores written modules in memory instead of on the host filesystem
	// (useful for unit tests and browser/WASM sandboxes).
	MemoryOnly bool
}

// ModuleInfo summarizes one parametric Lua module available via `require(Name)`.
type ModuleInfo struct {
	Name        string   `json:"name"`
	Path        string   `json:"path"`
	Builtin     bool     `json:"builtin"`
	Description string   `json:"description,omitempty"`
	Exports     []string `json:"exports,omitempty"`
	LineCount   int      `json:"line_count"`
}

// Library manages built-in `std.*` parametric CAD modules alongside an optional
// `*os.Root`-confined directory (or in-memory map) of reusable `.lua` modules.
type Library struct {
	cfg     LibraryConfig
	absRoot string

	mu      sync.Mutex
	osRoot  *os.Root
	memMods map[string]string // normalized module name -> Lua source
}

var (
	defaultROLibOnce sync.Once
	defaultROLib     *Library
	moduleExportRE   = regexp.MustCompile(`(?m)^\s*function\s+[A-Za-z_][A-Za-z0-9_]*\.([A-Za-z_][A-Za-z0-9_]*\s*\([^)]*\))`)
)

// DefaultReadOnlyLibrary returns a shared read-only Library exposing the built-in
// `std.fasteners`, `std.enclosures`, and `std.gears` parametric modules.
func DefaultReadOnlyLibrary() *Library {
	defaultROLibOnce.Do(func() {
		defaultROLib = &Library{
			cfg:     LibraryConfig{MemoryOnly: true, AllowWrite: false},
			memMods: make(map[string]string),
		}
	})
	return defaultROLib
}

// NewMemoryLibrary constructs an in-memory parametric module library (with `std.*` built-ins).
func NewMemoryLibrary(allowWrite bool) *Library {
	return &Library{
		cfg: LibraryConfig{
			MemoryOnly: true,
			AllowWrite: allowWrite,
		},
		memMods: make(map[string]string),
	}
}

// NewLibrary constructs a parametric CAD Library confined to cfg.Root via *os.Root.
// If cfg.Root does not exist yet on disk, directory creation is deferred lazily
// until the first WriteModule call so read-only sessions never litter empty folders.
func NewLibrary(cfg LibraryConfig) (*Library, error) {
	if cfg.MemoryOnly || strings.TrimSpace(cfg.Root) == "" {
		return NewMemoryLibrary(cfg.AllowWrite && cfg.MemoryOnly), nil
	}
	abs, err := filepath.Abs(filepath.Clean(strings.TrimSpace(cfg.Root)))
	if err != nil {
		return nil, fmt.Errorf("caddoc/library: resolve root %q: %w", cfg.Root, err)
	}
	lib := &Library{
		cfg:     cfg,
		absRoot: abs,
		memMods: make(map[string]string),
	}
	if st, statErr := os.Lstat(abs); statErr == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("caddoc/library: library root must not be a symlink: %s", abs)
		}
		if !st.IsDir() {
			return nil, fmt.Errorf("caddoc/library: library root is not a directory: %s", abs)
		}
		r, oErr := os.OpenRoot(abs)
		if oErr != nil {
			return nil, fmt.Errorf("caddoc/library: open root %s: %w", abs, oErr)
		}
		lib.osRoot = r
	}
	return lib, nil
}

// Close releases any underlying *os.Root handle.
func (l *Library) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.osRoot != nil {
		err := l.osRoot.Close()
		l.osRoot = nil
		return err
	}
	return nil
}

// RootDir returns the configured absolute root directory, or "" for memory-only libraries.
func (l *Library) RootDir() string {
	if l == nil {
		return ""
	}
	return l.absRoot
}

// AllowWrite reports whether module creation and editing are enabled.
func (l *Library) AllowWrite() bool {
	return l != nil && l.cfg.AllowWrite
}

func (l *Library) ensureOSRootForRead() *os.Root {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.osRoot != nil || l.absRoot == "" || l.cfg.MemoryOnly {
		return l.osRoot
	}
	st, err := os.Lstat(l.absRoot)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	r, err := os.OpenRoot(l.absRoot)
	if err != nil {
		return nil
	}
	l.osRoot = r
	return r
}

func (l *Library) ensureOSRootForWrite() (*os.Root, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.osRoot != nil {
		return l.osRoot, nil
	}
	if l.absRoot == "" {
		return nil, fmt.Errorf("library has no filesystem root configured")
	}
	if err := os.MkdirAll(l.absRoot, 0o755); err != nil {
		return nil, fmt.Errorf("create library root %s: %w", l.absRoot, err)
	}
	st, err := os.Lstat(l.absRoot)
	if err != nil {
		return nil, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("library root is a symlink: %s", l.absRoot)
	}
	r, err := os.OpenRoot(l.absRoot)
	if err != nil {
		return nil, err
	}
	l.osRoot = r
	return r, nil
}

// NormalizeModuleName converts a Lua require name or relative `.lua` path
// (e.g. `"enclosures.standoffs"`, `"enclosures/standoffs"`, `"standoffs.lua"`)
// into a canonical dotted module ID (`"enclosures.standoffs"`) and slash-separated
// relative file path (`"enclosures/standoffs.lua"`).
func NormalizeModuleName(raw string) (modName, relSlashPath string, err error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimSuffix(s, ".lua")
	s = strings.ReplaceAll(s, "\\", "/")
	s = strings.TrimPrefix(s, "./")
	if s == "" {
		return "", "", fmt.Errorf("module name is required")
	}
	if strings.Contains(s, "..") {
		return "", "", fmt.Errorf("invalid module name %q: '..' traversal is not allowed", raw)
	}
	s = strings.ReplaceAll(s, "/", ".")
	parts := strings.Split(s, ".")
	if len(parts) > 8 {
		return "", "", fmt.Errorf("module name %q exceeds maximum nesting depth (8)", raw)
	}
	for _, p := range parts {
		if p == "" {
			return "", "", fmt.Errorf("invalid module name %q", raw)
		}
		for i, r := range p {
			valid := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || (i > 0 && ((r >= '0' && r <= '9') || r == '-'))
			if !valid {
				return "", "", fmt.Errorf("invalid module segment %q in %q (use letters, digits, '_', '-')", p, raw)
			}
		}
	}
	modName = strings.Join(parts, ".")
	relSlashPath = strings.Join(parts, "/") + ".lua"
	return modName, relSlashPath, nil
}

func rejectSymlinkInRoot(r *os.Root, relSlash string) error {
	segs := strings.Split(filepath.FromSlash(relSlash), string(os.PathSeparator))
	cur := ""
	for _, seg := range segs {
		if cur == "" {
			cur = seg
		} else {
			cur = cur + string(os.PathSeparator) + seg
		}
		fi, err := r.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink components are not permitted inside parametric library: %s", relSlash)
		}
	}
	return nil
}

// ResolveSource looks up the Lua source code for module rawName (checking user
// modules first, then built-in `std.*` modules).
func (l *Library) ResolveSource(rawName string) (modName, source string, ok bool, err error) {
	modName, relSlash, err := NormalizeModuleName(rawName)
	if err != nil {
		return "", "", false, err
	}
	if builtinSrc, isBuiltin := builtinModules[modName]; isBuiltin {
		return modName, builtinSrc, true, nil
	}
	if l == nil {
		return modName, "", false, nil
	}

	l.mu.Lock()
	memSrc, inMem := l.memMods[modName]
	l.mu.Unlock()

	if inMem {
		return modName, memSrc, true, nil
	}
	osRoot := l.ensureOSRootForRead()
	if osRoot == nil {
		return modName, "", false, nil
	}
	if err := rejectSymlinkInRoot(osRoot, relSlash); err != nil {
		return modName, "", false, err
	}
	data, rErr := osRoot.ReadFile(filepath.FromSlash(relSlash))
	if rErr != nil {
		if os.IsNotExist(rErr) {
			return modName, "", false, nil
		}
		return modName, "", false, rErr
	}
	if len(data) > MaxLuaBytes {
		return modName, "", false, fmt.Errorf("module %q (%d B) exceeds max %d B", modName, len(data), MaxLuaBytes)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return modName, "", false, fmt.Errorf("module %q contains binary data", modName)
	}
	return modName, string(data), true, nil
}

// ListModules returns metadata for all built-in `std.*` modules and user-saved
// `.lua` modules in deterministic sorted order.
func (l *Library) ListModules() ([]ModuleInfo, error) {
	byName := make(map[string]ModuleInfo)
	for name, src := range builtinModules {
		_, relSlash, _ := NormalizeModuleName(name)
		byName[name] = summarizeModule(name, relSlash, src, true)
	}

	if l != nil {
		l.mu.Lock()
		for name, src := range l.memMods {
			_, relSlash, _ := NormalizeModuleName(name)
			byName[name] = summarizeModule(name, relSlash, src, false)
		}
		l.mu.Unlock()
		osRoot := l.ensureOSRootForRead()

		if osRoot != nil {
			rootFS := osRoot.FS()
			_ = fs.WalkDir(rootFS, ".", func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if d.IsDir() {
					if p != "." && strings.HasPrefix(d.Name(), ".") {
						return fs.SkipDir
					}
					return nil
				}
				if d.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(d.Name(), ".lua") {
					return nil
				}
				modName, relSlash, nErr := NormalizeModuleName(p)
				if nErr != nil || strings.HasPrefix(modName, "std.") || modName == "sdf" {
					return nil
				}
				raw, rErr := fs.ReadFile(rootFS, p)
				if rErr != nil || len(raw) > MaxLuaBytes || bytes.IndexByte(raw, 0) >= 0 {
					return nil
				}
				byName[modName] = summarizeModule(modName, relSlash, string(raw), false)
				return nil
			})
		}
	}

	names := make([]string, 0, len(byName))
	for k := range byName {
		names = append(names, k)
	}
	slices.Sort(names)

	out := make([]ModuleInfo, len(names))
	for i, k := range names {
		out[i] = byName[k]
	}
	return out, nil
}

func summarizeModule(name, relPath, src string, builtin bool) ModuleInfo {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var desc string
	for _, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			if desc != "" {
				break
			}
			continue
		}
		if !strings.HasPrefix(trimmed, "--") {
			break
		}
		comment := strings.TrimSpace(strings.TrimLeft(trimmed, "-"))
		comment = strings.TrimSpace(strings.TrimPrefix(comment, "@desc"))
		if comment != "" && desc == "" {
			desc = comment
		}
	}
	matches := moduleExportRE.FindAllStringSubmatch(src, 24)
	exports := make([]string, 0, len(matches))
	for _, m := range matches {
		sig := strings.Join(strings.Fields(m[1]), " ")
		if !slices.Contains(exports, sig) {
			exports = append(exports, sig)
		}
	}
	return ModuleInfo{
		Name:        name,
		Path:        relPath,
		Builtin:     builtin,
		Description: desc,
		Exports:     exports,
		LineCount:   len(lines),
	}
}

// ReadModule formats numbered lines (`NNN | code`) of module rawName.
func (l *Library) ReadModule(rawName string, startLine, maxLines int) (string, error) {
	modName, src, ok, err := l.ResolveSource(rawName)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("module %q not found (call lib_list to inspect available modules)", rawName)
	}
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	if startLine <= 0 {
		startLine = 1
	}
	if maxLines <= 0 || maxLines > 400 {
		maxLines = 200
	}
	if startLine > len(lines) {
		return fmt.Sprintf("Module %s has only %d lines (requested start_line=%d).", modName, len(lines), startLine), nil
	}
	endLine := min(len(lines), startLine+maxLines-1)

	var b strings.Builder
	fmt.Fprintf(&b, "-- module: %s (%d lines)\n", modName, len(lines))
	for i := startLine; i <= endLine; i++ {
		fmt.Fprintf(&b, "%03d | %s\n", i, lines[i-1])
	}
	if endLine < len(lines) {
		fmt.Fprintf(&b, "[... %d more lines; pass start_line=%d to continue]", len(lines)-endLine, endLine+1)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// SearchModules searches across all built-in and saved parametric `.lua` modules.
func (l *Library) SearchModules(query string, regexMode, caseSensitive bool, maxResults int) (string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", fmt.Errorf("search query is required")
	}
	if maxResults <= 0 || maxResults > 100 {
		maxResults = 40
	}
	var re *regexp.Regexp
	if regexMode {
		prefix := ""
		if !caseSensitive {
			prefix = "(?i)"
		}
		var err error
		re, err = regexp.Compile(prefix + query)
		if err != nil {
			return "", fmt.Errorf("invalid regex %q: %w", query, err)
		}
	}
	needle := query
	if !caseSensitive {
		needle = strings.ToLower(needle)
	}

	mods, err := l.ListModules()
	if err != nil {
		return "", err
	}

	var out strings.Builder
	hits := 0
	truncated := false
	for _, info := range mods {
		_, src, ok, rErr := l.ResolveSource(info.Name)
		if rErr != nil || !ok {
			continue
		}
		lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
		for idx, ln := range lines {
			matched := false
			if re != nil {
				matched = re.MatchString(ln)
			} else if caseSensitive {
				matched = strings.Contains(ln, needle)
			} else {
				matched = strings.Contains(strings.ToLower(ln), needle)
			}
			if !matched {
				continue
			}
			hits++
			if hits > maxResults {
				truncated = true
				break
			}
			fmt.Fprintf(&out, "%s:%d: %s\n", info.Name, idx+1, strings.TrimSpace(ln))
		}
		if truncated {
			break
		}
	}
	if hits == 0 {
		return fmt.Sprintf("No matches for %q across %d module(s).", query, len(mods)), nil
	}
	header := fmt.Sprintf("%d match(es) found:\n", min(hits, maxResults))
	if truncated {
		header = fmt.Sprintf("Showing first %d matches (truncated):\n", maxResults)
	}
	return strings.TrimRight(header+out.String(), "\n"), nil
}

// ValidateModuleSource compiles and dry-runs candidate Lua module source inside
// an isolated sandbox VM, verifying Lua 5.1 syntax, top-level execution, and
// that the module returns a non-nil table or function for `require(modName)`.
func (l *Library) ValidateModuleSource(ctx context.Context, rawName, content string) (ModuleInfo, error) {
	modName, relSlash, err := NormalizeModuleName(rawName)
	if err != nil {
		return ModuleInfo{}, err
	}
	if modName == "sdf" || strings.HasPrefix(modName, "std.") {
		return ModuleInfo{}, fmt.Errorf("module %q is a reserved built-in module; choose a custom name (e.g. \"brackets.nema17\")", modName)
	}
	if strings.TrimSpace(content) == "" {
		return ModuleInfo{}, fmt.Errorf("module content must not be empty")
	}
	if len(content) > MaxLuaBytes {
		return ModuleInfo{}, fmt.Errorf("module %q (%d B) exceeds max %d B", modName, len(content), MaxLuaBytes)
	}
	if strings.IndexByte(content, 0) >= 0 {
		return ModuleInfo{}, fmt.Errorf("module %q contains NUL bytes", modName)
	}

	if ctx == nil {
		ctx = context.Background()
	}
	L := lua.NewState(lua.Options{
		SkipOpenLibs:  true,
		CallStackSize: 256,
		RegistrySize:  1024 * 32,
	})
	defer L.Close()
	openSafeLuaLibs(L)

	bld := NewSDFBuilder()
	installSDFModule(L, bld, func(string, SDF3, string, color.NRGBA) error { return nil })
	L.SetGlobal("print", L.NewFunction(func(*lua.LState) int { return 0 }))
	installSandboxedRequire(L, l, map[string]string{modName: content})

	execCtx, cancel := context.WithTimeout(ctx, DefaultLuaTimeout)
	defer cancel()
	L.SetContext(scriptContext(execCtx))

	fn, loadErr := L.Load(strings.NewReader(content), "<"+modName+">")
	if loadErr != nil {
		return ModuleInfo{}, fmt.Errorf("%s", formatNamedLuaError(modName, content, loadErr))
	}
	L.Push(fn)
	if callErr := L.PCall(0, 1, nil); callErr != nil {
		return ModuleInfo{}, fmt.Errorf("%s", formatNamedLuaError(modName, content, callErr))
	}
	ret := L.Get(-1)
	if ret.Type() != lua.LTTable && ret.Type() != lua.LTFunction {
		return ModuleInfo{}, fmt.Errorf(
			"module %q returned %s; parametric library modules must end with `return M` (a table of constructor functions or a function)",
			modName, ret.Type().String(),
		)
	}
	if sdfErr := bld.Raw().Err(); sdfErr != nil {
		bld.Raw().ClearErrors()
		return ModuleInfo{}, fmt.Errorf("module %q SDF error: %w", modName, sdfErr)
	}
	return summarizeModule(modName, relSlash, content, false), nil
}

// WriteModule validates and atomically writes `<modName>.lua` into the confined library.
func (l *Library) WriteModule(ctx context.Context, rawName, content string) (ModuleInfo, error) {
	if l == nil || !l.cfg.AllowWrite {
		return ModuleInfo{}, fmt.Errorf("parametric library write access is disabled")
	}
	info, err := l.ValidateModuleSource(ctx, rawName, content)
	if err != nil {
		return ModuleInfo{}, err
	}
	normalizedContent := strings.TrimRight(strings.ReplaceAll(content, "\r\n", "\n"), "\n") + "\n"

	if l.cfg.MemoryOnly {
		l.mu.Lock()
		l.memMods[info.Name] = normalizedContent
		l.mu.Unlock()
		return info, nil
	}

	osRoot, err := l.ensureOSRootForWrite()
	if err != nil {
		return ModuleInfo{}, err
	}
	if err := rejectSymlinkInRoot(osRoot, info.Path); err != nil {
		return ModuleInfo{}, err
	}
	relOS := filepath.FromSlash(info.Path)
	if dir := filepath.Dir(relOS); dir != "." && dir != "" {
		if err := osRoot.MkdirAll(dir, 0o755); err != nil {
			return ModuleInfo{}, fmt.Errorf("mkdir %s: %w", dir, err)
		}
	}
	if err := osRoot.WriteFile(relOS, []byte(normalizedContent), 0o644); err != nil {
		return ModuleInfo{}, fmt.Errorf("write %s: %w", info.Path, err)
	}
	return info, nil
}

// EditModule applies a unique or `[upto]`-anchored replacement (matching
// ds4-go/workspacetool/edit.go) to an existing user module and validates the result.
func (l *Library) EditModule(ctx context.Context, rawName, oldText, newText string) (ModuleInfo, error) {
	if l == nil || !l.cfg.AllowWrite {
		return ModuleInfo{}, fmt.Errorf("parametric library write access is disabled")
	}
	modName, _, err := NormalizeModuleName(rawName)
	if err != nil {
		return ModuleInfo{}, err
	}
	if modName == "sdf" || strings.HasPrefix(modName, "std.") {
		return ModuleInfo{}, fmt.Errorf("cannot edit built-in module %q; copy or wrap it in a new module name", modName)
	}
	_, curSrc, ok, err := l.ResolveSource(modName)
	if err != nil {
		return ModuleInfo{}, err
	}
	if !ok {
		return ModuleInfo{}, fmt.Errorf("module %q does not exist yet (create it with lib_write)", modName)
	}
	start, end, _, err := FindEditSpan(curSrc, oldText)
	if err != nil {
		return ModuleInfo{}, err
	}
	updated := curSrc[:start] + newText + curSrc[end:]
	return l.WriteModule(ctx, modName, updated)
}

// PromptIndex formats a compact catalog of built-in `std.*` + user-saved modules
// for injection into LLM system/turn prompts.
func (l *Library) PromptIndex() string {
	mods, err := l.ListModules()
	if err != nil || len(mods) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Parametric Lua modules available via `require(\"<module>\")`:\n")
	for _, m := range mods {
		tag := ""
		if !m.Builtin {
			tag = " [saved]"
		}
		fmt.Fprintf(&b, "  - %s%s", m.Name, tag)
		if m.Description != "" {
			fmt.Fprintf(&b, ": %s", m.Description)
		}
		if len(m.Exports) > 0 {
			fmt.Fprintf(&b, " -> %s", strings.Join(m.Exports, ", "))
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// FindEditSpan locates a unique `old` match inside `data`, supporting an optional
// `[upto]` marker between unique head and tail anchors (ported from ds4-go/workspacetool).
func FindEditSpan(data, old string) (start, end int, anchored bool, err error) {
	const marker = "[upto]"
	if old == "" {
		return 0, 0, false, fmt.Errorf("old text must not be empty")
	}
	if !strings.Contains(old, marker) {
		first := strings.Index(data, old)
		if first < 0 {
			return 0, 0, false, fmt.Errorf("target text not found")
		}
		if strings.Contains(data[first+len(old):], old) {
			return 0, 0, false, fmt.Errorf("target text is not unique (include surrounding lines or use [upto] between unique anchors)")
		}
		return first, first + len(old), false, nil
	}
	if strings.Count(old, marker) != 1 {
		return 0, 0, false, fmt.Errorf("target text may contain at most one [upto] marker")
	}
	parts := strings.SplitN(old, marker, 2)
	head := parts[0]
	tail := strings.TrimLeft(parts[1], "\r\n")
	if strings.TrimSpace(head) == "" || strings.TrimSpace(tail) == "" {
		return 0, 0, false, fmt.Errorf("both head and tail anchors around [upto] must be non-empty")
	}
	headPos := strings.Index(data, head)
	if headPos < 0 {
		return 0, 0, false, fmt.Errorf("head anchor before [upto] not found")
	}
	if strings.Contains(data[headPos+len(head):], head) {
		return 0, 0, false, fmt.Errorf("head anchor before [upto] is not unique")
	}
	afterHead := headPos + len(head)
	tailRel := strings.Index(data[afterHead:], tail)
	if tailRel < 0 {
		return 0, 0, false, fmt.Errorf("tail anchor after [upto] not found after head anchor")
	}
	if strings.Contains(data[afterHead+tailRel+len(tail):], tail) {
		return 0, 0, false, fmt.Errorf("tail anchor after [upto] is not unique")
	}
	return headPos, afterHead + tailRel + len(tail), true, nil
}

// WrapSceneAsModule converts a top-level CAD scene script (which calls
// `sdf.register(name, shape)`) into a reusable parametric library module
// exposing `M.build(opts)` (where `opts.part` selects a named sub-part or
// defaults to the primary registered SDF3 shape).
func WrapSceneAsModule(modName, sceneLua string) string {
	var body strings.Builder
	for _, ln := range strings.Split(strings.TrimSpace(sceneLua), "\n") {
		body.WriteString("    ")
		body.WriteString(ln)
		body.WriteByte('\n')
	}
	return fmt.Sprintf(`-- Parametric CAD module %s (captured from CADPad scene; edit M.build(opts) to expose custom parameters).
local _base_sdf = require("sdf")
local _base_require = require
local M = {}

function M.build(opts)
  opts = opts or {}
  local _parts = {}
  local _primary = nil
  local _sdf_proxy = setmetatable({
    register = function(name, shape)
      _parts[name] = shape
      _primary = shape
    end,
  }, { __index = _base_sdf })
  local require = function(name)
    if name == "sdf" then
      return _sdf_proxy
    end
    return _base_require(name)
  end
  do
%s  end
  if opts.part and _parts[opts.part] then
    return _parts[opts.part]
  end
  return _primary
end

return M
`, modName, body.String())
}

// Built-in standard parametric engineering modules always available via require("std.*").
var builtinModules = map[string]string{
	"std.fasteners": `-- Parametric fastener bosses, counterbores, and bolt-circle patterns.
local sdf = require("sdf")
local M = {}

function M.counterbore_cutter(opts)
  opts = opts or {}
  local d = opts.d or 3.4
  local head_d = opts.head_d or (d * 1.85)
  local head_h = opts.head_depth or d
  local len = opts.length or 20.0
  local shaft = sdf.cylinder(d * 0.5, len):translate(0, 0, -len * 0.5)
  local head = sdf.cylinder(head_d * 0.5, head_h + 1.0):translate(0, 0, (head_h + 1.0) * 0.5 - 0.05)
  return shaft:union(head)
end

function M.tapped_boss(opts)
  opts = opts or {}
  local m = opts.m or 3.0
  local pitch = opts.pitch or 0.5
  local od = opts.outer_d or (m * 2.4)
  local h = opts.height or 8.0
  local body = sdf.cylinder(od * 0.5, h, 0.25):ground(0)
  local tap = sdf.thread_iso(m, pitch, h + 1.0, false):ground(-0.5)
  return body:diff(tap)
end

function M.bolt_circle(shape_or_opts, radius, count)
  if type(shape_or_opts) == "table" then
    local opts = shape_or_opts
    local n = opts.count or 4
    local orbit = opts.orbit_r or opts.radius or 12.0
    local cd = opts.clearance_d or opts.d or 3.4
    local h = opts.h or opts.height or 24.0
    local hole = opts.shape or sdf.cylinder(cd * 0.5, h)
    return hole:translate(orbit, 0, 0):circ_array(n)
  end
  return shape_or_opts:translate(radius or 12.0, 0, 0):circ_array(count or 4)
end

return M
`,
	"std.enclosures": `-- Parametric electronics shells, PCB standoff arrays, and vent grilles.
local sdf = require("sdf")
local M = {}

local function clamp_box_r(x, y, z, r)
  local m = math.min(x, math.min(y, z))
  return math.max(0.0, math.min(r or 0.0, m * 0.45))
end

function M.hollow_box(opts)
  opts = opts or {}
  local w = opts.w or 60.0
  local d = opts.d or 44.0
  local h = opts.h or 24.0
  local wall = opts.wall or 2.4
  local r = clamp_box_r(w, d, h, opts.fillet or opts.r or 2.0)
  local outer = sdf.box(w, d, h, r):ground(0)
  local iw = math.max(1.0, w - wall * 2.0)
  local id = math.max(1.0, d - wall * 2.0)
  local inner_r = clamp_box_r(iw, id, h, math.max(0.2, r - wall * 0.5))
  local cavity = sdf.box(iw, id, h, inner_r):ground(wall)
  return outer:diff(cavity)
end

function M.pcb_standoffs(opts)
  opts = opts or {}
  local sx = (opts.span_x or 44.0) * 0.5
  local sy = (opts.span_y or 28.0) * 0.5
  local h = opts.height or opts.h or 6.0
  local od = opts.outer_d or 6.2
  local id = opts.hole_d or 2.6
  local z0 = opts.z_base or 0.0
  local post = sdf.cylinder(od * 0.5, h, math.min(0.2, h * 0.2)):diff(sdf.cylinder(id * 0.5, h + 2.0)):ground(z0)
  local p1 = post:translate(sx, sy, 0)
  local p2 = post:translate(-sx, sy, 0)
  local p3 = post:translate(sx, -sy, 0)
  local p4 = post:translate(-sx, -sy, 0)
  return p1:union(p2, p3, p4)
end

function M.vent_grille(opts)
  opts = opts or {}
  local n = opts.count or opts.slots or 5
  local slen = opts.slot_len or 16.0
  local sw = opts.slot_w or 2.0
  local depth = opts.depth or 8.0
  local pitch = opts.pitch or (sw * 2.2)
  local r = clamp_box_r(slen, depth, sw, sw * 0.35)
  local slot = sdf.box(slen, depth, sw, r)
  return slot:array(1, 1, n, 0, 0, pitch):center_xy()
end

return M
`,
	"std.gears": `-- Parametric spur gears and flanged bushings.
local sdf = require("sdf")
local M = {}

function M.spur_gear(opts)
  opts = opts or {}
  local teeth = math.max(6, math.floor(opts.teeth or 14))
  local mod_mm = opts.module_mm or (opts.pitch_r and (opts.pitch_r * 2.0 / teeth)) or 2.0
  local thick = opts.thickness or 6.0
  local bore_d = opts.bore_d or 6.0
  local pitch_r = (teeth * mod_mm) * 0.5
  local root_r = math.max(bore_d * 0.65, pitch_r - 1.25 * mod_mm)
  local tooth_w = math.pi * mod_mm * 0.48
  local tooth_h = 2.25 * mod_mm

  local disk = sdf.cylinder(root_r, thick, math.min(0.2, thick * 0.2))
  local tr = math.min(0.15, 0.45 * math.min(tooth_h, math.min(tooth_w, thick)))
  local tooth = sdf.box(tooth_h, tooth_w, thick, tr):translate(root_r + tooth_h * 0.35, 0, 0)
  local body = disk:k(0.25):union(tooth:circ_array(teeth))

  if opts.hub_d and opts.hub_h and opts.hub_h > thick then
    local hub = sdf.cylinder(opts.hub_d * 0.5, opts.hub_h, 0.25):ground(-thick * 0.5)
    body = body:k(0.4):union(hub)
  end
  local bore = sdf.cylinder(bore_d * 0.5, (opts.hub_h or thick) * 3.0)
  return body:diff(bore):ground(0)
end

function M.flanged_bushing(opts)
  opts = opts or {}
  local id = opts.inner_d or opts.bore_d or 8.0
  local od = opts.outer_d or opts.body_od or (id + 4.0)
  local fd = opts.flange_d or (od + 6.0)
  local fh = opts.flange_h or 2.5
  local th = opts.total_h or opts.h or 12.0
  local sleeve = sdf.cylinder(od * 0.5, th, math.min(0.2, th * 0.2)):ground(0)
  local flange = sdf.cylinder(fd * 0.5, fh, math.min(0.25, fh * 0.25)):ground(0)
  local bore = sdf.cylinder(id * 0.5, th * 2.5)
  return sleeve:k(0.35):union(flange):diff(bore)
end

return M
`,
}
