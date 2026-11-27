package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Ctx is what a step sees while one package is being assembled.
type Ctx struct {
	Recipe   *Recipe
	Pkg      string            // package being built (main or a subpackage)
	WorkDir  string            // the recipe directory
	SrcDir   string            // fetched sources
	PkgDir   string            // staging root
	Modes    map[string]int64  // explicit modes, keyed by package path without a leading slash
	Links    map[string]string // symlinks, same keys, to their targets
	Targets  *Targets          // the targets list
	Depends  []string          // dependencies added by steps
	Suggests []string          // suggestions added by steps
	Scripts  map[string]*Parts // maintainer-script fragments
	Menu     *menuApp          // the app the menu step registered, for the boot step
}

// menuApp is what the boot step needs from the menu step.
type menuApp struct {
	Service, Exec string
	Entry         bool
}

// Parts holds the fragments a step contributes to one maintainer script.
type Parts struct{ Fragments []string }

func (c *Ctx) fragment(script, text string) {
	p := c.Scripts[script]
	if p == nil {
		p = &Parts{}
		c.Scripts[script] = p
	}
	p.Fragments = append(p.Fragments, text)
}

func (c *Ctx) addDepend(d string) {
	name, _, _, _ := ParseDepend(d)
	if hasDepend(c.Depends, name) || hasDepend(c.Recipe.Package.Depends, name) {
		return
	}
	c.Depends = append(c.Depends, d)
}

func (c *Ctx) addSuggest(d string) {
	name, _, _, _ := ParseDepend(d)
	if hasDepend(c.Suggests, name) || hasDepend(c.Recipe.Package.Suggests, name) {
		return
	}
	c.Suggests = append(c.Suggests, d)
}

func (c *Ctx) expand(s string) string {
	return os.Expand(s, func(k string) string {
		switch k {
		case "srcdir":
			return c.SrcDir
		case "pkgdir":
			return c.PkgDir
		case "workdir":
			return c.WorkDir
		}
		return "$" + k
	})
}

type stepKind struct {
	apply    func(c *Ctx, with *yaml.Node) error
	finalize func(c *Ctx, with *yaml.Node) error
}

var stepKinds map[string]stepKind

func init() {
	stepKinds = map[string]stepKind{
		"install":         {apply: stepInstall},
		"symlink":         {apply: stepSymlink},
		"target-selector": {apply: stepTargetSelector},
		"menu":            {apply: stepMenu},
		"boot":            {apply: stepBoot},
		"speech-provider": {apply: stepSpeech, finalize: finalizeSpeech},
		"checksums":       {finalize: finalizeChecksums},
	}
}

func decodeWith(n *yaml.Node, out any) error {
	if n.Kind == 0 {
		return errors.New("missing with")
	}
	data, err := yaml.Marshal(n)
	if err != nil {
		return err
	}
	if err := decodeStrict(data, out); err != nil {
		return friendlyYAML(err, false)
	}
	return nil
}

// packagePath validates a destination and returns it without the leading
// slash. Packages may install anywhere on the reader, such as /etc/init.d for
// a boot hook; the path must be absolute and free of ".." parts.
func packagePath(p string) (string, error) {
	if !path.IsAbs(p) {
		return "", fmt.Errorf("destination %q must be absolute", p)
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return "", fmt.Errorf("destination %q must not contain ..", p)
		}
	}
	clean := path.Clean(p)
	if clean == "/" {
		return "", fmt.Errorf("destination %q is the root directory", p)
	}
	return strings.TrimPrefix(clean, "/"), nil
}

func parseMode(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	m, err := strconv.ParseInt(s, 8, 32)
	if err != nil || m < 0 || m > 0o777 {
		return 0, fmt.Errorf("invalid mode %q (use an octal string like \"0755\")", s)
	}
	return m, nil
}

// ---- install ----------------------------------------------------------

type installWith struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
	Mode string `yaml:"mode"`
}

func stepInstall(c *Ctx, n *yaml.Node) error {
	var w installWith
	if err := decodeWith(n, &w); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	dest, err := packagePath(c.expand(w.To))
	if err != nil {
		return fmt.Errorf("install: %w", err)
	}
	mode, err := parseMode(w.Mode)
	if err != nil {
		return fmt.Errorf("install: %w", err)
	}
	from := c.expand(w.From)
	if !filepath.IsAbs(from) {
		from = filepath.Join(c.WorkDir, from)
	}
	info, err := os.Lstat(from)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("install: %q does not exist. Paths are relative to the recipe directory; if a build step should create it, check that step", w.From)
	}
	if err != nil {
		return fmt.Errorf("install: %w", err)
	}
	// Symlinks are kept as symlinks, whether named directly or found in a tree.
	if info.Mode()&fs.ModeSymlink != 0 {
		return c.copyLink(from, dest)
	}
	if !info.IsDir() {
		return c.copyFile(from, dest, mode, info)
	}
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		target := path.Join(dest, filepath.ToSlash(rel))
		if fi.Mode()&fs.ModeSymlink != 0 {
			return c.copyLink(p, target)
		}
		return c.copyFile(p, target, mode, fi)
	})
}

func (c *Ctx) copyLink(src, dest string) error {
	target, err := os.Readlink(src)
	if err != nil {
		return err
	}
	return c.addLink(dest, filepath.ToSlash(target))
}

func (c *Ctx) addLink(dest, target string) error {
	if target == "" || strings.ContainsAny(target, "\x00\r\n") {
		return fmt.Errorf("invalid symlink target %q", target)
	}
	if c.Links == nil {
		c.Links = map[string]string{}
	}
	c.Links[dest] = target
	return nil
}

// ---- target-selector --------------------------------------------------

// stepTargetSelector installs a script after replacing @TARGETS@ and @MODELS@
// with the tables from the targets list. It is how bread-feeds gets its
// bread-target script.
func stepTargetSelector(c *Ctx, n *yaml.Node) error {
	var w installWith
	if err := decodeWith(n, &w); err != nil {
		return fmt.Errorf("target-selector: %w", err)
	}
	if c.Targets == nil {
		return errors.New("target-selector: no targets list loaded")
	}
	dest, err := packagePath(c.expand(w.To))
	if err != nil {
		return fmt.Errorf("target-selector: %w", err)
	}
	mode, err := parseMode(w.Mode)
	if err != nil {
		return fmt.Errorf("target-selector: %w", err)
	}
	from := c.expand(w.From)
	if !filepath.IsAbs(from) {
		from = filepath.Join(c.WorkDir, from)
	}
	script, err := os.ReadFile(from)
	if err != nil {
		return fmt.Errorf("target-selector: %w", err)
	}
	script = bytes.ReplaceAll(script, []byte("\r\n"), []byte("\n"))
	var table, models strings.Builder
	for _, name := range c.Targets.TargetOrder {
		table.WriteString("\n" + name + " " + strings.Join(c.Targets.Targets[name].Patterns(), " "))
	}
	table.WriteString("\n")
	for _, model := range c.Targets.ModelOrder {
		models.WriteString("\n" + model + " " + c.Targets.Platform.Models[model])
	}
	models.WriteString("\n")
	script = bytes.ReplaceAll(script, []byte("@TARGETS@"), []byte(table.String()))
	script = bytes.ReplaceAll(script, []byte("@MODELS@"), []byte(models.String()))
	if mode == 0 {
		mode = 0o755
	}
	return c.put(dest, script, mode)
}

// ---- symlink ----------------------------------------------------------

type symlinkWith struct {
	Path   string `yaml:"path"`
	Target string `yaml:"target"`
}

func stepSymlink(c *Ctx, n *yaml.Node) error {
	var w symlinkWith
	if err := decodeWith(n, &w); err != nil {
		return fmt.Errorf("symlink: %w", err)
	}
	dest, err := packagePath(c.expand(w.Path))
	if err != nil {
		return fmt.Errorf("symlink: %w", err)
	}
	return c.addLink(dest, w.Target)
}

func (c *Ctx) copyFile(src, dest string, mode int64, info fs.FileInfo) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if mode == 0 {
		mode = 0o644
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
	}
	return c.put(dest, data, mode)
}

func (c *Ctx) put(dest string, data []byte, mode int64) error {
	target := filepath.Join(c.PkgDir, filepath.FromSlash(dest))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(target, data, 0o644); err != nil {
		return err
	}
	c.Modes[dest] = mode
	return nil
}

// ---- menu -------------------------------------------------------------

type menuWith struct {
	AppID          string   `yaml:"app_id"`
	ID             int      `yaml:"id"`
	Name           string   `yaml:"name"`
	Exec           string   `yaml:"exec"`
	Service        string   `yaml:"service"`
	Entry          *bool    `yaml:"entry"`
	Extensions     []string `yaml:"extensions"`
	ExtensionsMode string   `yaml:"extensions_mode"`
	File           string   `yaml:"file"`
}

// The rules bread-menu checks a registry file against (its check()), so a
// recipe that builds is one the reader accepts.
var (
	servicePattern   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	appIDPattern     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,96}$`)
	labelPattern     = regexp.MustCompile(`^[A-Za-z0-9 ._+()-]{1,64}$`)
	execPattern      = regexp.MustCompile(`^/[A-Za-z0-9 _./=:+,@%-]{0,399}$`)
	extensionPattern = regexp.MustCompile(`^\.[a-z0-9_+-]{1,15}$`)
)

// reservedActivities are the activity numbers bread-menu keeps for system
// apps (menuext.h reserved_ids). Any other number from 1000 to 1999 is refused.
var reservedActivities = map[int]string{
	1000: "org.librebraille.DevelopmentTools",
	1001: "org.librebraille.PackageManager",
	1002: "org.bread.menutest.1002",
	1003: "org.bread.menutest.1003",
	1004: "org.librebraille.BrailleShell",
}

// requireDepend adds a dependency a step needs, or explains that the recipe
// already pins the same package lower than that.
func (c *Ctx) requireDepend(step, d string) error {
	name, _, version, _ := ParseDepend(d)
	for _, have := range c.Recipe.Package.Depends {
		hn, op, hv, _ := ParseDepend(have)
		if hn != name {
			continue
		}
		if (op == ">=" || op == ">>" || op == "=") && CompareVersions(hv, version) >= 0 {
			return nil
		}
		return fmt.Errorf("%s: needs %s, but depends lists %q. Raise it to %s", step, d, have, d)
	}
	c.addDepend(d)
	return nil
}

const bread = "/opt/lib/bread-menuext/bread-menu"
const appsDir = "/opt/etc/bread-menu/apps.d"

func stepMenu(c *Ctx, n *yaml.Node) error {
	var w menuWith
	if err := decodeWith(n, &w); err != nil {
		return fmt.Errorf("menu: %w", err)
	}
	entry := w.Entry == nil || *w.Entry
	if !appIDPattern.MatchString(w.AppID) || strings.HasPrefix(w.AppID, "com.humanware.") {
		return fmt.Errorf("menu: app_id %q is not valid. Use a reverse-DNS name of your own, such as org.yourname.notes: up to 96 letters, digits and . _ -, not starting with com.humanware.", w.AppID)
	}
	if strings.HasPrefix(w.AppID, "org.example.") {
		return fmt.Errorf("menu: app_id %s is a placeholder. Use a reverse-DNS name of your own, such as org.yourname.notes", w.AppID)
	}
	switch {
	case w.ID == 0:
		// bread-menu sync allocates the activity number.
	case w.ID < 100 || w.ID > 65535:
		return errors.New("menu: id must be from 100 to 65535. It's best left out, so the reader picks a free number")
	case w.ID >= 1000 && w.ID <= 1999 && reservedActivities[w.ID] != w.AppID:
		if owner, ok := reservedActivities[w.ID]; ok {
			return fmt.Errorf("menu: id %d is reserved for %s", w.ID, owner)
		}
		return errors.New("menu: ids 1000 to 1999 are reserved for system apps")
	}
	if !labelPattern.MatchString(w.Name) {
		return fmt.Errorf("menu: name %q is not valid. Use up to 64 letters, digits, spaces and . _ + ( ) -", w.Name)
	}
	if !execPattern.MatchString(w.Exec) {
		return fmt.Errorf("menu: exec %q is not valid. Use an absolute command of up to 400 characters: letters, digits, spaces and _ . / = : + , @ %% -, with no shell quoting", w.Exec)
	}
	if !servicePattern.MatchString(w.Service) {
		return fmt.Errorf("menu: service %q is not valid. Use the app's D-Bus service name without com.humanware.app.: a lowercase letter, then up to 47 lowercase letters, digits and _", w.Service)
	}
	var extensions []string
	seen := map[string]bool{}
	for _, e := range w.Extensions {
		e = strings.ToLower(e)
		if !extensionPattern.MatchString(e) {
			return fmt.Errorf("menu: extension %q is not valid. Write each with its dot, such as .txt: up to 15 letters, digits and _ + - after it", e)
		}
		if seen[e] {
			return fmt.Errorf("menu: extension %s is listed twice", e)
		}
		seen[e] = true
		extensions = append(extensions, e)
	}
	if len(extensions) > 32 {
		return errors.New("menu: extensions can list at most 32")
	}
	switch w.ExtensionsMode {
	case "":
	case "override", "fallback":
		if len(extensions) == 0 {
			return errors.New("menu: extensions_mode needs extensions")
		}
	default:
		return fmt.Errorf("menu: extensions_mode %q is not valid. Use override or fallback", w.ExtensionsMode)
	}
	file := w.File
	if file == "" {
		file = c.Pkg + ".conf"
	}
	if strings.ContainsAny(file, "/\\") || !strings.HasSuffix(file, ".conf") {
		return fmt.Errorf("menu: file must be a plain NAME.conf, not %q", file)
	}
	var lines []string
	if w.ID != 0 {
		lines = append(lines, fmt.Sprintf("id=%d", w.ID))
	}
	lines = append(lines, "app_id="+w.AppID, "name="+w.Name, "exec="+w.Exec)
	if len(extensions) > 0 {
		lines = append(lines, "extensions="+strings.Join(extensions, "|"))
	}
	if w.ExtensionsMode != "" {
		lines = append(lines, "extensions_mode="+w.ExtensionsMode)
	}
	if entry {
		lines = append(lines, "menu="+w.Name)
	}
	lines = append(lines, "service="+w.Service)
	if err := c.put(strings.TrimPrefix(appsDir, "/")+"/"+file, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	// bread-menuext 0.3-1 reads free-form app_ids and allocates missing ids;
	// bread-app-runtime 0.3-4 then opens the activity from BREAD_ACTIVITY.
	if err := c.requireDepend("menu", "bread-menuext >= 0.3-1"); err != nil {
		return err
	}
	if fields := strings.Fields(w.Exec); len(fields) > 0 && fields[0] == "/opt/bin/bread-app-run" {
		if err := c.requireDepend("menu", "bread-app-runtime >= 0.3-4"); err != nil {
			return err
		}
	}
	c.Menu = &menuApp{Service: w.Service, Exec: w.Exec, Entry: entry}
	label := titleWords(w.Name)
	noun, action := "registration", "added"
	if entry {
		noun = "menu entry"
	}
	c.fragment("postinst", fmt.Sprintf(`status=0
/bin/sh %s sync --require %s || status=$?
case "$status" in
    0) ;;
    3) echo '%s: the root filesystem is read-only; the %s is %s at the next boot.' >&2 ;;
    *) echo "%s: menu registration failed (bread-menu exit $status)." >&2; exit 1 ;;
esac
`, bread, w.Service, shq(label), noun, action, shq(label)))
	conf := appsDir + "/" + file
	c.fragment("prerm", fmt.Sprintf(`conf=%s
if [ -e "$conf" ] || [ -L "$conf" ]; then mv -f "$conf" "$conf.removing"; fi
status=0
/bin/sh %s sync --require %s || status=$?
case "$status" in
    0|3)
        rm -f "$conf.removing"
        [ "$status" = 0 ] || echo '%s: the root filesystem is read-only; the %s is removed at the next boot.' >&2 ;;
    *)
        if [ -e "$conf.removing" ] || [ -L "$conf.removing" ]; then mv -f "$conf.removing" "$conf"; fi
        echo "%s: menu removal failed (bread-menu exit $status)." >&2
        exit 1 ;;
esac
`, conf, bread, w.Service, shq(label), noun, shq(label)))
	return nil
}

func shq(s string) string { return strings.ReplaceAll(s, "'", `'\''`) }

// ---- boot -------------------------------------------------------------

type bootWith struct {
	Start   string `yaml:"start"`
	Program string `yaml:"program"`
	Order   string `yaml:"order"`
}

var orderPattern = regexp.MustCompile(`^[0-9]{2}$`)

// stepBoot gives the app the menu step registered an Entware boot hook: it starts the app at
// boot through bread-menu's launcher (start: boot), or leaves that to the menu, where Baker
// starts it when it is first chosen (start: menu). Either way the app is stopped, and waited
// for, before the package is removed, and an upgrade stops the running copy so the new one
// replaces it.
func stepBoot(c *Ctx, n *yaml.Node) error {
	var w bootWith
	if n.Kind != 0 {
		if err := decodeWith(n, &w); err != nil {
			return fmt.Errorf("boot: %w", err)
		}
	}
	if c.Menu == nil {
		return errors.New("boot: put it after the menu step, whose app it starts and stops")
	}
	switch w.Start {
	case "", "boot":
		w.Start = "boot"
		if !c.Menu.Entry {
			return errors.New("boot: an app without a menu entry has no launcher to start at boot. Use start: menu, or give it a menu entry")
		}
	case "menu":
	default:
		return fmt.Errorf("boot: start %q is not valid. Use boot (start it at boot) or menu (Baker starts it when it is first chosen)", w.Start)
	}
	if w.Order == "" {
		w.Order = "81"
	}
	if !orderPattern.MatchString(w.Order) {
		return fmt.Errorf("boot: order %q is not valid. Use two digits, 00 to 99 (higher starts later; bread-menu syncs at 61)", w.Order)
	}
	program, err := bootProgram(c, w.Program)
	if err != nil {
		return err
	}
	name := "S" + w.Order + c.Pkg
	hook := "/opt/etc/init.d/" + name
	launcher := "/usr/bin/bread-" + strings.ReplaceAll(c.Menu.Service, "_", "-")
	launch := fmt.Sprintf("if [ -x %[1]s ]; then %[1]s >/tmp/%[2]s.log 2>&1 & else echo '%[2]s: not registered yet; see bread-menu status' >&2; fi", launcher, c.Pkg)
	start, when := ":", "# Started by Baker when it is first chosen in the menu, not at boot."
	// An upgrade replaces a running copy: start: boot starts the new one whether or not the old
	// one was running, start: menu only when it was, as the menu would otherwise start it.
	restart := `"$0" stop; "$0" start`
	if w.Start == "boot" {
		when = "# Started at boot through bread-menu's launcher, which bread-menuext's boot hook brings up to date first."
		start = launch
	} else if c.Menu.Entry {
		restart = `if running; then "$0" stop; ` + launch + `; fi`
	} else {
		// Another app opens it, so it is left for that app to open again.
		restart = `"$0" stop`
	}
	// A program the package installs: a compiled one is matched by its executable, a script by
	// being the first argument its interpreter was given (other than options), so that an
	// interpreter's other processes are never stopped.
	match := fmt.Sprintf(`running() { start-stop-daemon -K -t -q -x %[1]s; }
signal() { start-stop-daemon -K -q -x %[1]s || :; }`, program.path)
	if !program.compiled {
		match = fmt.Sprintf(`pids() {
    for dir in /proc/[0-9]*; do
        tr '\0' '\n' 2>/dev/null <"$dir/cmdline" | awk -v p=%[1]s 'NR > 1 && !/^-/ { found = $0 == p; exit } END { exit !found }' && echo "${dir#/proc/}"
    done
}
running() { [ -n "$(pids)" ]; }
signal() { kill $(pids) 2>/dev/null || :; }`, program.path)
	}
	script := fmt.Sprintf(`#!/bin/sh
# Entware boot hook. Offline package roots never execute this hook.
%[4]s
set -eu
PATH=/opt/bin:/opt/sbin:/usr/sbin:/usr/bin:/sbin:/bin
%[5]s
case "${1:-start}" in
    start) %[1]s ;;
    stop)
        # Wait for the app to exit, so removing the package never deletes its files under it.
        signal
        for second in 1 2 3 4 5; do running || break; sleep 1; done ;;
    restart) %[2]s ;;
    *) echo 'Usage: %[3]s {start|stop|restart}' >&2; exit 2 ;;
esac
`, start, restart, name, when, match)
	if err := c.put(strings.TrimPrefix(hook, "/"), []byte(script), 0o755); err != nil {
		return err
	}
	// After the menu step's sync, so the launcher is in place; before its removal sync.
	c.fragment("postinst", hook+" restart\n")
	c.fragment("prerm", hook+" stop\n")
	return nil
}

type bootTarget struct {
	path     string
	compiled bool // an ELF executable, rather than a script its interpreter runs
}

// bootProgram is the app's own program, which the package must install: the given one, or the
// first absolute path in the menu step's exec after bread-app-run. Stopping anything else, such
// as the interpreter of /opt/bin/python3 /opt/lib/app/app.py, would stop every process it runs.
func bootProgram(c *Ctx, program string) (bootTarget, error) {
	given := program != ""
	if !given {
		for _, tok := range strings.Fields(c.Menu.Exec) {
			if strings.HasPrefix(tok, "/") && tok != "/opt/bin/bread-app-run" {
				program = tok
				break
			}
		}
	}
	if !execPattern.MatchString(program) || strings.Contains(program, " ") {
		return bootTarget{}, fmt.Errorf("boot: program %q is not valid. Name the app's own program, the absolute path of the process to stop", program)
	}
	dest, err := packagePath(program)
	if err != nil {
		return bootTarget{}, fmt.Errorf("boot: %w", err)
	}
	f, err := os.Open(filepath.Join(c.PkgDir, filepath.FromSlash(dest)))
	if err != nil {
		if given {
			return bootTarget{}, fmt.Errorf("boot: program %s is not in the package. Name the app's own program, and install it in an earlier step", program)
		}
		return bootTarget{}, fmt.Errorf("boot: the menu's exec runs %s, which this package doesn't install, so stopping it could stop other apps. Set program to the app's own program, such as the script an interpreter runs", program)
	}
	defer f.Close()
	magic := make([]byte, 4)
	n, _ := io.ReadFull(f, magic)
	return bootTarget{path: program, compiled: n == 4 && string(magic) == "\x7fELF"}, nil
}

func titleWords(s string) string {
	words := strings.Fields(s)
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

// ---- speech-provider --------------------------------------------------

type speechWith struct {
	ID           string `yaml:"id"`
	Name         string `yaml:"name"`
	DefaultVoice string `yaml:"default-voice"`
}

var engineIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,62}$`)

func stepSpeech(c *Ctx, n *yaml.Node) error {
	var w speechWith
	if err := decodeWith(n, &w); err != nil {
		return fmt.Errorf("speech-provider: %w", err)
	}
	if !engineIDPattern.MatchString(w.ID) {
		return fmt.Errorf("speech-provider: invalid id %q", w.ID)
	}
	for _, r := range w.Name {
		if r < 32 {
			return errors.New("speech-provider: invalid name")
		}
	}
	// nls-speech provides the runtime on NLS firmware, and bread-native-speech
	// provides it on Braille Reader firmware.
	c.addDepend("bread-speech-runtime >= 0.6-3")
	c.addSuggest("enhanced-speech-settings >= 0.6-3")
	// NLS discovers providers immediately. The native server snapshots its voice
	// catalogue at startup; refresh metadata and request a reboot on that profile.
	hook := fmt.Sprintf(`helper=/opt/lib/bread-speech-common/providers
if [ -x "$helper" ]; then "$helper" refresh '%s'; fi
if [ -r /etc/sw-versions ] &&
   [ "$(awk 'NF { print $1 ":" $2 }' /etc/sw-versions)" = Braille_Reader:2.6.0_build5120 ]; then
    if [ -x /opt/bin/bread-native-speech ]; then
        if [ ! -x /opt/bin/nls-speech ] && [ -f /opt/etc/bread-native-speech.migration ]; then
            /opt/bin/bread-native-speech enable
        else
            /opt/bin/bread-native-speech refresh || echo 'Speech metadata will refresh at the next boot.' >&2
        fi
    fi
    mkdir -p /run
    touch /run/reboot-required
    grep -Fqx 'bread-native-speech' /run/reboot-required.pkgs 2>/dev/null || printf '%%s\n' bread-native-speech >> /run/reboot-required.pkgs
    echo 'REBOOT REQUIRED: native speech voices are refreshed when the audio server starts.'
fi
`, shq(w.ID))
	c.fragment("postinst", hook+"echo 'Reopen Settings > Speech to select the synthesizer and voice.'\n")
	c.fragment("postrm", hook)
	// Restore owned native primary/secondary selections while the provider and
	// live service still exist. Upgrades preserve the selected engine and voice.
	c.fragment("prerm", fmt.Sprintf(`if [ -r /etc/sw-versions ] &&
   [ "$(awk 'NF { print $1 ":" $2 }' /etc/sw-versions)" = Braille_Reader:2.6.0_build5120 ] &&
   [ -x /opt/lib/bread-native-speech/registry ]; then
    /opt/lib/bread-native-speech/registry restore-engine '%s'
fi
`, shq(w.ID)))
	return nil
}

// finalizeSpeech checks that the package installs the provider manifest.
func finalizeSpeech(c *Ctx, n *yaml.Node) error {
	var w speechWith
	if err := decodeWith(n, &w); err != nil {
		return err
	}
	// The manifest must exist in exactly one of the bread-speech or older
	// nls-speech directories.
	found := 0
	for _, dir := range []string{"bread-speech", "nls-speech"} {
		manifest := "opt/share/" + dir + "/synthesizers/" + w.ID + ".conf"
		if _, ok := c.Modes[manifest]; ok {
			found++
		} else if _, err := os.Stat(filepath.Join(c.PkgDir, filepath.FromSlash(manifest))); err == nil {
			found++
		}
	}
	if found != 1 {
		return fmt.Errorf("speech-provider: package must install exactly one of /opt/share/bread-speech/synthesizers/%s.conf or /opt/share/nls-speech/synthesizers/%s.conf", w.ID, w.ID)
	}
	return nil
}

// ---- checksums --------------------------------------------------------

type checksumsWith struct {
	To    string `yaml:"to"`
	Paths string `yaml:"paths"`
}

// finalizeChecksums writes a SHA256SUMS file covering every other regular
// file in the package. Symlinks are skipped. paths picks the format that the
// package's own verifier expects: "relative" writes opt/..., "absolute" /opt/...
func finalizeChecksums(c *Ctx, n *yaml.Node) error {
	var w checksumsWith
	if err := decodeWith(n, &w); err != nil {
		return fmt.Errorf("checksums: %w", err)
	}
	if w.Paths != "relative" && w.Paths != "absolute" {
		return errors.New("checksums: paths must be relative or absolute")
	}
	to := w.To
	if to == "" {
		to = "/opt/lib/" + c.Pkg + "/SHA256SUMS"
	}
	dest, err := packagePath(to)
	if err != nil {
		return fmt.Errorf("checksums: %w", err)
	}
	files, err := c.stagedFiles()
	if err != nil {
		return err
	}
	prefix := ""
	if w.Paths == "absolute" {
		prefix = "/"
	}
	var b bytes.Buffer
	for _, f := range files {
		if f.Name == dest {
			return errors.New("checksums: the checksum file is generated by breadpkg")
		}
		if f.Link != "" {
			continue
		}
		h := sha256.Sum256(f.Data)
		fmt.Fprintf(&b, "%s  %s%s\n", hex.EncodeToString(h[:]), prefix, f.Name)
	}
	return c.put(dest, b.Bytes(), 0o644)
}

// stagedFiles lists every file and symlink in the package, sorted. Symlinks
// come from the symlink and install steps and from links a runs step made in
// the staging root.
func (c *Ctx) stagedFiles() ([]File, error) {
	var files []File
	seen := map[string]bool{}
	err := filepath.WalkDir(c.PkgDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(c.PkgDir, p)
		name := filepath.ToSlash(rel)
		seen[name] = true
		if fi.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			files = append(files, File{Name: name, Mode: 0o777, Link: filepath.ToSlash(target)})
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		mode, ok := c.Modes[name]
		if !ok {
			mode = 0o644
			if fi.Mode()&0o111 != 0 {
				mode = 0o755
			}
		}
		files = append(files, File{Name: name, Mode: mode, Data: data})
		return nil
	})
	if err != nil {
		return nil, err
	}
	for name, target := range c.Links {
		if seen[name] {
			return nil, fmt.Errorf("/%s is both a file and a symlink", name)
		}
		files = append(files, File{Name: name, Mode: 0o777, Link: target})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}
