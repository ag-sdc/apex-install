package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// Scope detection
//
// apexm prefers the *user* scope (multi-API, multi-arch, no privileges) even
// when running as root. System scope (the traditional /apex layout) is only
// selected when we are actually on an Android system, on a Bionic userland, or
// when the caller explicitly asks for it with --system/--rootdir.
// ---------------------------------------------------------------------------

func isAndroidSystem() bool {
	for _, p := range []string{"/system/build.prop", "/apex/com.android.runtime", "/system/bin/app_process"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func isBionicUserland() bool {
	for _, p := range []string{
		"/lib/ld-android.so", "/lib64/ld-android.so",
		"/system/bin/linker", "/system/bin/linker64",
		"/apex/com.android.runtime/bin/linker64",
	} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// systemScopeActive reports whether the system ([root]) context should be used.
func systemScopeActive(force bool, rootDir string) bool {
	if force || rootDir != "" {
		return true
	}
	return isAndroidSystem() || isBionicUserland()
}

// ---------------------------------------------------------------------------
// Install root composition
//
// user scope   : <install_path>/<api>/<arch>/<microarch>
// system scope : <install_path>   (i.e. /apex, never scoped)
// ---------------------------------------------------------------------------

var archTokens = map[string]bool{
	"x86_64": true, "x86": true, "i686": true, "i386": true,
	"aarch64": true, "arm64": true, "arm": true, "armv7a": true,
	"riscv64": true, "riscv32": true, "any": true, "noarch": true,
}

var microArchTokenRe = regexp.MustCompile(`^(v?[0-9]+([._][0-9]+)*|i[3-6]86|native)$`)

// normalizeMicroArch canonicalises microarchitecture spellings so that "2",
// "v2" and "v2_0" all map onto the same scope directory.
func normalizeMicroArch(m string) string {
	m = sanitizeSegment(m)
	if m == "" {
		return ""
	}
	if regexp.MustCompile(`^[0-9]+([._][0-9]+)*$`).MatchString(m) {
		m = "v" + m
	}
	return strings.ReplaceAll(m, ".", "_")
}

func sanitizeSegment(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "/", "_")
	s = strings.ReplaceAll(s, "\\", "_")
	s = strings.ReplaceAll(s, " ", "_")
	return s
}

// installRootFor composes the effective install root for one API/arch/microarch
// triple. System scope is never scoped by API level (there is only one /apex).
func installRootFor(base string, api int, arch, march string, system bool) string {
	if system || base == "" {
		return base
	}
	segs := []string{base}
	if api > 0 {
		segs = append(segs, strconv.Itoa(api))
	}
	if a := sanitizeSegment(arch); a != "" {
		segs = append(segs, a)
	}
	if m := normalizeMicroArch(march); m != "" {
		segs = append(segs, m)
	}
	return filepath.Join(segs...)
}

// pkgMountName is the per-package directory name inside an install root:
// <arch>[.<microarch>].<org>.<name>
func pkgMountName(arch, march, name string) string {
	a := sanitizeSegment(arch)
	m := normalizeMicroArch(march)
	switch {
	case a != "" && m != "":
		return a + "." + m + "." + name
	case a != "":
		return a + "." + name
	default:
		return name
	}
}

// splitPkgDirName recovers the package name from a mount directory name. It
// accepts both the new (<arch>[.<march>].<name>) and the legacy (<name>) form.
func splitPkgDirName(dir string) string {
	if dir == "" || dir == "." || dir == ".." {
		return dir
	}
	parts := strings.Split(dir, ".")
	if len(parts) < 2 {
		return dir
	}
	if !archTokens[parts[0]] {
		return dir
	}
	rest := parts[1:]
	if len(rest) > 1 && microArchTokenRe.MatchString(rest[0]) {
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return dir
	}
	return strings.Join(rest, ".")
}

// downloadDirName is the on-disk cache entry for a downloaded package:
// <org>.<name>@<version>%<arch>[.<microarch>]-<api>
func downloadDirName(name, version, arch, march, api string) string {
	out := fmt.Sprintf("%s@%s", name, version)
	var meta string
	if a := sanitizeSegment(arch); a != "" {
		meta = a
	}
	if m := normalizeMicroArch(march); m != "" {
		if meta != "" {
			meta += "." + m
		} else {
			meta = m
		}
	}
	if v := sanitizeSegment(api); v != "" && v != "0" {
		if meta != "" {
			meta += "-" + v
		} else {
			meta = v
		}
	}
	if meta != "" {
		out += "%" + meta
	}
	return out
}

// isScopeDir reports whether an entry name is a bare scope component
// (api level, architecture or microarchitecture) rather than a package.
func isScopeDir(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") {
		return false
	}
	if _, err := strconv.Atoi(name); err == nil {
		return true
	}
	if archTokens[name] || microArchTokenRe.MatchString(name) {
		return true
	}
	return false
}

// scopeDirsUnder expands a root into itself plus every nested scope directory
// (depth limited), so queries can walk <root>/<api>/<arch>/<march>.
func scopeDirsUnder(root string, depth int) []string {
	var out []string
	var walk func(dir string, left int)
	walk = func(dir string, left int) {
		out = append(out, dir)
		if left <= 0 {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() && isScopeDir(e.Name()) {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			walk(filepath.Join(dir, n), left-1)
		}
	}
	walk(root, depth)
	return out
}

// findInstalledPkgDir locates the mount directory of an installed package,
// tolerating both the scoped (<arch>[.<march>].<name>) and legacy (<name>)
// layouts. It returns the first match found, preferring the newest layout.
func findInstalledPkgDir(roots []string, pkgName string) (string, bool) {
	for _, root := range roots {
		if root == "" {
			continue
		}
		for _, dir := range scopeDirsUnder(root, 3) {
			candidate := filepath.Join(dir, pkgName)
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				if hasApexManifest(candidate) || dirHasContent(candidate) {
					return candidate, true
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() || isScopeDir(e.Name()) || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				if splitPkgDirName(e.Name()) == pkgName {
					path := filepath.Join(dir, e.Name())
					if hasApexManifest(path) || dirHasContent(path) {
						return path, true
					}
				}
			}
		}
	}
	return "", false
}

func dirHasContent(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) > 0
}

// ---------------------------------------------------------------------------
// Installed-package metadata
//
// The mount directory name carries architecture information but not the
// version, so each install drops a small .apexmeta marker. It lets query and
// dependency resolution distinguish "same package, stale payload" from
// "package already correct", which is what caused old API payloads to be
// reused for newer API builds.
// ---------------------------------------------------------------------------

const apexMetaFile = ".apexmeta"

type apexMeta struct {
	Name        string
	Version     string
	Arch        string
	MicroArch   string
	APILevel    string
	DownloadDir string
}

func readApexMeta(dir string) *apexMeta {
	f, err := os.Open(filepath.Join(dir, apexMetaFile))
	if err != nil {
		return nil
	}
	defer f.Close()
	m := &apexMeta{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "name":
			m.Name = strings.TrimSpace(v)
		case "version":
			m.Version = strings.TrimSpace(v)
		case "arch":
			m.Arch = strings.TrimSpace(v)
		case "microarch":
			m.MicroArch = strings.TrimSpace(v)
		case "api":
			m.APILevel = strings.TrimSpace(v)
		case "download_dir":
			m.DownloadDir = strings.TrimSpace(v)
		}
	}
	return m
}

func writeApexMeta(dir string, m *apexMeta) {
	if m == nil || dir == "" {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "name=%s\nversion=%s\narch=%s\nmicroarch=%s\napi=%s\ndownload_dir=%s\n",
		m.Name, m.Version, m.Arch, m.MicroArch, m.APILevel, m.DownloadDir)
	if err := os.WriteFile(filepath.Join(dir, apexMetaFile), []byte(b.String()), 0644); err != nil {
		LogV("failed to write %s in %s: %v", apexMetaFile, dir, err)
	}
}

func parseApiLevelInt(s string) int {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return v
}

// installedState reports whether a package is mounted in the expected scope and
// whether the mount holds the expected version.
func installedState(root, name, version, arch, march, api string) (exists bool, versionMatch bool, dir string) {
	target := filepath.Join(root, pkgMountName(arch, march, name))
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		meta := readApexMeta(target)
		if meta == nil || meta.Version == "" {
			// Legacy install without metadata: the scope path already pins
			// api/arch/microarch, so presence is enough.
			return true, true, target
		}
		return true, meta.Version == version, target
	}
	return false, false, target
}

// installedSearchRoots lists the roots that may hold installed packages for the
// active scope, most specific first.
func installedSearchRoots(apiLevel int, arch, march string) []string {
	var roots []string
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		roots = append(roots, p)
	}
	add(installRootFor(ActiveConfig.InstallPath, apiLevel, arch, march, SystemScope))
	add(ActiveConfig.InstallPath)
	// Other accounts' user scopes are closer to the active scope than the
	// legacy /apex tree, which on a build host is usually a leftover.
	for _, p := range foreignUserScopeRoots() {
		add(p)
	}
	if !SystemScope {
		add(installRootFor("/apex", 0, "", "", true))
	}
	if sp := os.Getenv("APEX_SEARCH_PATH"); sp != "" {
		for _, p := range filepath.SplitList(sp) {
			add(expandTilde(p))
		}
	}
	return roots
}

// parseScopeMeta splits a download-directory metadata suffix
// "<arch>[.<microarch>]-<api>" into its parts.
func parseScopeMeta(meta string) (arch, march, api string) {
	if meta == "" {
		return "", "", ""
	}
	rest := meta
	if idx := strings.LastIndex(rest, "-"); idx > 0 {
		if _, err := strconv.Atoi(rest[idx+1:]); err == nil {
			api = rest[idx+1:]
			rest = rest[:idx]
		}
	}
	parts := strings.Split(rest, ".")
	if len(parts) > 0 {
		arch = parts[0]
	}
	if len(parts) > 1 {
		march = strings.Join(parts[1:], ".")
	}
	return arch, march, api
}

// initDirectories lists every directory the active scope needs: the effective
// install root (API/arch/microarch scoped in user scope), the download cache,
// the repository database cache and the merge root when merging is enabled.
func initDirectories() []string {
	root := installRootFor(ActiveConfig.InstallPath, CliAPILevel, CliArch, CliMicroArch, SystemScope)
	dirs := []string{root, filepath.Join(root, ".installed"), ActiveConfig.DownloadPath, ActiveConfig.DBCacheDir}
	if ActiveConfig.MergePath != "" {
		dirs = append(dirs, ActiveConfig.MergePath)
	}
	if dir := filepath.Dir(ActiveConfig.RepoPath); dir != "" && dir != "." {
		dirs = append(dirs, dir)
	}
	seen := map[string]bool{}
	out := dirs[:0]
	for _, d := range dirs {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// foreignUserScopeRoots lists the user-scope install roots of other local
// accounts. A build container often installs a host tool as root and then
// builds as an unprivileged user (or the reverse); the payloads are identical,
// so lookups fall back to those scopes while installs stay per-user.
func foreignUserScopeRoots() []string {
	if SystemScope || isAndroidSystem() || isBionicUserland() {
		return nil
	}
	var roots []string
	candidates := []string{"/root/.apex/mnt"}
	if homes, err := filepath.Glob("/home/*/.apex/mnt"); err == nil {
		candidates = append(candidates, homes...)
	}
	self := ""
	if home, err := os.UserHomeDir(); err == nil {
		self = filepath.Join(home, ".apex", "mnt")
	}
	seen := map[string]bool{}
	for _, c := range candidates {
		if c == "" || c == self || seen[c] {
			continue
		}
		if info, err := os.Stat(c); err != nil || !info.IsDir() {
			continue
		}
		seen[c] = true
		roots = append(roots, c)
	}
	sort.Strings(roots)
	return roots
}
