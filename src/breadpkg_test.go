package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The recipes in testdata each exercise one feature:
//
//	braille-shell  an app with a menu registration and its own scripts
//	boot-hook      a file outside /opt, a symlink, and relative checksums
//	tts-demo       a speech engine: speech-provider, a tree install, absolute checksums
//	feeds          an arch all package that fills in the target selector
//	multi          a package with a subpackage and a postrm
//	nls-speech     a package that policy limits to NLS eReader hardware
const targetsFile = "testdata/targets.json"

// copyRecipe copies testdata/NAME into a temp directory so builds never touch the repo.
func copyRecipe(t *testing.T, name string) string {
	t.Helper()
	src := filepath.Join("testdata", name)
	dst := filepath.Join(t.TempDir(), name)
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if top := strings.Split(filepath.ToSlash(rel), "/")[0]; top == "dist" || top == ".breadpkg" {
			return fs.SkipDir
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// edit rewrites a copied recipe's package.yaml. Each test changes one line.
func edit(t *testing.T, dir, old, new string) {
	t.Helper()
	path := filepath.Join(dir, "package.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), old) {
		t.Fatalf("package.yaml has no %q", old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func buildOpts(out string) BuildOptions {
	return BuildOptions{TargetsFile: targetsFile, OutDir: out}
}

// build builds a testdata recipe and returns the first package it wrote.
func build(t *testing.T, name string) (string, *IPK) {
	t.Helper()
	return buildDir(t, copyRecipe(t, name))
}

func buildDir(t *testing.T, dir string) (string, *IPK) {
	t.Helper()
	outputs, err := Build(dir, buildOpts(""))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(outputs[0])
	if err != nil {
		t.Fatal(err)
	}
	ipk, err := ParseIPK(data)
	if err != nil {
		t.Fatal(err)
	}
	return outputs[0], ipk
}

func buildFails(t *testing.T, dir, want string) {
	t.Helper()
	if _, err := Build(dir, buildOpts("")); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("build error = %v, want %q", err, want)
	}
}

func dataFile(t *testing.T, ipk *IPK, name string) File {
	t.Helper()
	for _, f := range ipk.Data {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("data file %s missing", name)
	return File{}
}

func script(t *testing.T, ipk *IPK, name string) string {
	t.Helper()
	f := ipk.controlFile(name)
	if f == nil {
		t.Fatalf("package has no %s script", name)
	}
	return string(f.Data)
}

func contains(t *testing.T, what, text string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Errorf("%s lacks %q:\n%s", what, w, text)
		}
	}
}

// ---- braille-shell: an app with a menu registration -------------------

func TestBuildBrailleShell(t *testing.T) {
	_, ipk := build(t, "braille-shell")
	contains(t, "control", string(ipk.controlFile("control").Data),
		"Package: braille-shell\n", "Version: 0.2-2\n", "Architecture: armv7-3.2\n", "Section: utils\n",
		"Priority: optional\n", "Depends: bread-app-runtime (>= 0.3-4), bread-menuext (>= 0.3-1)\n",
		"License: MIT\n", "Reboot-Required: yes\n",
		"Bread-Targets: braille-reader-2.6.0 nls-ereader-3.0.1 nls-ereader-3.1.0\n")

	conf := dataFile(t, ipk, "opt/etc/bread-menu/apps.d/braille-shell.conf")
	want := "id=1004\napp_id=org.librebraille.BrailleShell\nname=braille shell\n" +
		"exec=/opt/bin/bread-app-run /opt/lib/braille-shell/braille-shell --daemon\nservice=braille_shell\n"
	if string(conf.Data) != want || conf.Mode != 0o644 {
		t.Errorf("registry file = %q mode %o", conf.Data, conf.Mode)
	}
	if m := dataFile(t, ipk, "opt/etc/init.d/S80braille-shell").Mode; m != 0o755 {
		t.Errorf("init script mode %o", m)
	}

	post := script(t, ipk, "postinst")
	if !strings.HasPrefix(post, header) ||
		!strings.Contains(post, "/bin/sh /opt/lib/bread-menuext/bread-menu sync --require braille_shell") ||
		!strings.HasSuffix(post, "echo 'REBOOT REQUIRED: restart the reader to finish installing braille-shell.'\n") {
		t.Errorf("postinst:\n%s", post)
	}
	// reboot-required: true marks the reboot after the package's own commands.
	if a, b := strings.Index(post, "S80braille-shell start"), strings.Index(post, "touch /run/reboot-required"); !(a > 0 && b > a) {
		t.Errorf("postinst marks the reboot before its own commands (start %d, marker %d):\n%s", a, b, post)
	}
	contains(t, "postinst", post, `printf '%s\n' 'braille-shell' >> /run/reboot-required.pkgs`, "[ -L /run/reboot-required ]")
	prerm := script(t, ipk, "prerm")
	i, j, k := strings.Index(prerm, "upgrade) exit 0"), strings.Index(prerm, "S80braille-shell stop"), strings.Index(prerm, `mv -f "$conf" "$conf.removing"`)
	m := strings.Index(prerm, "finish removing braille-shell")
	if !(i > 0 && j > i && k > j && m > k) {
		t.Errorf("prerm order is wrong (upgrade %d, stop %d, removal %d, reboot %d):\n%s", i, j, k, m, prerm)
	}
	contains(t, "preinst", script(t, ipk, "preinst"),
		"*/Braille_Reader/2.6.0_build5120|_NLSBR20/NLS_eReader/3.0.1_build3486|_NLSBR20/NLS_eReader/3.1.0_build4432")
	if ipk.controlFile("postrm") != nil {
		t.Error("braille-shell has no postrm")
	}
}

// A package that needs a reboot but has no scripts of its own still gets the marker.
func TestRebootMarkerAlone(t *testing.T) {
	dir := copyRecipe(t, "boot-hook")
	edit(t, dir, "license: MIT", "license: MIT\n  reboot-required: true")
	_, ipk := buildDir(t, dir)
	contains(t, "postinst", script(t, ipk, "postinst"), "finish installing boot-hook")
	prerm := script(t, ipk, "prerm")
	contains(t, "prerm", prerm, "upgrade) exit 0", "finish removing boot-hook")
	for _, s := range []string{"postinst", "prerm"} {
		if out, err := exec.Command("sh", "-n", "-c", script(t, ipk, s)).CombinedOutput(); err != nil {
			t.Errorf("%s does not parse: %v\n%s", s, err, out)
		}
	}
	if ipk.controlFile("postrm") != nil {
		t.Error("the reboot marker belongs in postinst and prerm only")
	}
	if ipk.controlFile("conffiles") != nil {
		t.Error("boot-hook has no conffiles")
	}
}

func TestConffiles(t *testing.T) {
	dir := copyRecipe(t, "boot-hook")
	edit(t, dir, "license: MIT", "license: MIT\n  conffiles: [/opt/lib/boot-hook/boot-hook.sh, /etc/init.d/S61boot-hook]")
	out, ipk := buildDir(t, dir)
	if got := string(ipk.controlFile("conffiles").Data); got != "/opt/lib/boot-hook/boot-hook.sh\n/etc/init.d/S61boot-hook\n" {
		t.Errorf("conffiles = %q", got)
	}
	if problems, _ := LintFile(out, LintOptions{}); len(problems) > 0 {
		t.Errorf("lint: %v", problems)
	}

	for name, c := range map[string]struct{ list, want string }{
		"missing": {"[/opt/etc/nope.conf]", "/opt/etc/nope.conf is not in the package"},
		"symlink": {"[/opt/bin/boot-hook]", "is a symlink"},
	} {
		dir := copyRecipe(t, "boot-hook")
		edit(t, dir, "license: MIT", "license: MIT\n  conffiles: "+c.list)
		t.Run(name, func(t *testing.T) { buildFails(t, dir, c.want) })
	}
}

func TestSubpackageConffiles(t *testing.T) {
	dir := copyRecipe(t, "multi")
	edit(t, dir, "    pipeline:", "    conffiles: [/opt/share/doc/hello/README.txt]\n    pipeline:")
	outputs, err := Build(dir, buildOpts(""))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{false, true} {
		data, _ := os.ReadFile(outputs[i])
		ipk, err := ParseIPK(data)
		if err != nil {
			t.Fatal(err)
		}
		if got := ipk.controlFile("conffiles") != nil; got != want {
			t.Errorf("%s has conffiles = %v, want %v", filepath.Base(outputs[i]), got, want)
		}
	}
}

func TestMenuWithoutID(t *testing.T) {
	dir := copyRecipe(t, "braille-shell")
	edit(t, dir, "      app_id: org.librebraille.BrailleShell\n      id: 1004\n", "      app_id: org.yourname.shell\n")
	edit(t, dir, "exec: /opt/bin/bread-app-run /opt/lib/braille-shell/braille-shell --daemon", "exec: /opt/lib/braille-shell/braille-shell --daemon")
	edit(t, dir, "    - bread-app-runtime >= 0.3-4\n", "    - bread-app-runtime >= 0.2-5\n")
	_, ipk := buildDir(t, dir)
	conf := string(dataFile(t, ipk, "opt/etc/bread-menu/apps.d/braille-shell.conf").Data)
	if !strings.HasPrefix(conf, "app_id=org.yourname.shell\n") || strings.Contains(conf, "id=1") {
		t.Errorf("registry file without id:\n%s", conf)
	}
	// Without bread-app-run in exec, the step leaves the runtime version to the recipe.
	contains(t, "control", string(ipk.controlFile("control").Data),
		"Depends: bread-app-runtime (>= 0.2-5), bread-menuext (>= 0.3-1)\n")
}

func TestMenuErrors(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"missing app_id":   {"      app_id: org.librebraille.BrailleShell\n", "", `app_id "" is not valid`},
		"humanware app_id": {"app_id: org.librebraille.BrailleShell", "app_id: com.humanware.shell", "not starting with com.humanware."},
		"reserved id":      {"app_id: org.librebraille.BrailleShell", "app_id: org.yourname.shell", "id 1004 is reserved for org.librebraille.BrailleShell"},
		"system id range":  {"id: 1004", "id: 1500", "ids 1000 to 1999 are reserved"},
		"id too low":       {"id: 1004", "id: 99", "id must be from 100 to 65535"},
		"runtime too old":  {"bread-app-runtime >= 0.3-4", "bread-app-runtime >= 0.2-5", `needs bread-app-runtime >= 0.3-4, but depends lists "bread-app-runtime >= 0.2-5"`},
		"runtime unpinned": {"bread-app-runtime >= 0.3-4", "bread-app-runtime", "Raise it to bread-app-runtime >= 0.3-4"},
		// bread-menu's own rules for a registry file.
		"uppercase service": {"service: braille_shell", "service: Braille_Shell", `service "Braille_Shell" is not valid`},
		"long service":      {"service: braille_shell", "service: " + strings.Repeat("s", 49), "up to 47 lowercase letters"},
		"name characters":   {"name: braille shell", "name: \"braille shell!\"", `name "braille shell!" is not valid`},
		"long name":         {"name: braille shell", "name: " + strings.Repeat("n", 65), "up to 64 letters"},
		"relative exec":     {"exec: /opt/bin/bread-app-run", "exec: bread-app-run", `exec "bread-app-run`},
		"exec quoting":      {"--daemon", "--daemon 'x'", "with no shell quoting"},
		"bad extension":     {"entry: false", "entry: false\n      extensions: [txt]", `extension "txt" is not valid`},
		"same extension":    {"entry: false", "entry: false\n      extensions: [.txt, .TXT]", "extension .txt is listed twice"},
		"mode alone":        {"entry: false", "entry: false\n      extensions_mode: override", "extensions_mode needs extensions"},
		"unknown mode":      {"entry: false", "entry: false\n      extensions: [.txt]\n      extensions_mode: always", `extensions_mode "always" is not valid`},
	} {
		dir := copyRecipe(t, "braille-shell")
		edit(t, dir, c.old, c.new)
		t.Run(name, func(t *testing.T) { buildFails(t, dir, c.want) })
	}
}

// File types the app opens go in the registry file as bread-menu reads them: lowercase, joined by |.
func TestMenuExtensions(t *testing.T) {
	dir := copyRecipe(t, "braille-shell")
	edit(t, dir, "entry: false", "entry: false\n      extensions: [.TXT, .brf]\n      extensions_mode: fallback")
	_, ipk := buildDir(t, dir)
	contains(t, "registry", string(dataFile(t, ipk, "opt/etc/bread-menu/apps.d/braille-shell.conf").Data),
		"extensions=.txt|.brf\nextensions_mode=fallback\n")
}

// bootRecipe is braille-shell with the boot step in place of its own init script and scripts.
func bootRecipe(t *testing.T, menu, boot string) string {
	t.Helper()
	dir := copyRecipe(t, "braille-shell")
	edit(t, dir, "  - uses: install\n    with: {from: files/S80braille-shell, to: /opt/etc/init.d/S80braille-shell, mode: \"0755\"}\n", "")
	edit(t, dir, "entry: false", menu+boot)
	for _, f := range []string{"postinst", "prerm"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The boot step starts the app at boot through bread-menu's launcher, or leaves it to the menu;
// either way it stops the app, and waits, before removal, and restarts it after an upgrade.
func TestBoot(t *testing.T) {
	dir := bootRecipe(t, "entry: true", "\n  - uses: boot\n    with: {order: \"80\"}")
	if err := os.WriteFile(filepath.Join(dir, "fixtures/braille-shell"), armProgram(), 0o755); err != nil {
		t.Fatal(err)
	}
	_, ipk := buildDir(t, dir)
	hook := dataFile(t, ipk, "opt/etc/init.d/S80braille-shell")
	if hook.Mode != 0o755 {
		t.Errorf("boot hook mode %o", hook.Mode)
	}
	contains(t, "boot hook", string(hook.Data),
		"    start) if [ -x /usr/bin/bread-braille-shell ]; then /usr/bin/bread-braille-shell >/tmp/braille-shell.log 2>&1 & else",
		"running() { start-stop-daemon -K -t -q -x /opt/lib/braille-shell/braille-shell; }",
		"signal() { start-stop-daemon -K -q -x /opt/lib/braille-shell/braille-shell || :; }",
		`restart) "$0" stop; "$0" start ;;`)
	if out, err := exec.Command("sh", "-n", "-c", string(hook.Data)).CombinedOutput(); err != nil {
		t.Errorf("boot hook does not parse: %v\n%s", err, out)
	}
	post, pre := script(t, ipk, "postinst"), script(t, ipk, "prerm")
	if sync, restart := strings.Index(post, "bread-menu sync"), strings.Index(post, "S80braille-shell restart"); sync < 0 || restart < sync {
		t.Errorf("postinst restarts before the menu sync:\n%s", post)
	}
	if stop, sync := strings.Index(pre, "S80braille-shell stop"), strings.Index(pre, "bread-menu sync"); stop < 0 || sync < stop {
		t.Errorf("prerm stops after the menu removal:\n%s", pre)
	}
	contains(t, "prerm", pre, "upgrade) exit 0")

	// Left to the menu: the hook starts nothing at boot, and an upgrade starts the new copy only
	// if the old one was running, through the launcher of its menu entry.
	_, ipk = buildDir(t, bootRecipe(t, "entry: true", "\n  - uses: boot\n    with: {start: menu}"))
	hook = dataFile(t, ipk, "opt/etc/init.d/S81braille-shell")
	contains(t, "boot hook", string(hook.Data), "    start) : ;;", "first chosen in the menu",
		`restart) if running; then "$0" stop; if [ -x /usr/bin/bread-braille-shell ]; then /usr/bin/bread-braille-shell`)
	contains(t, "postinst", script(t, ipk, "postinst"), "/opt/etc/init.d/S81braille-shell restart\n")
	// Without a menu entry another app opens it, so an upgrade only stops it, and needs no launcher.
	_, ipk = buildDir(t, bootRecipe(t, "entry: false", "\n  - uses: boot\n    with: {start: menu}"))
	contains(t, "boot hook", string(dataFile(t, ipk, "opt/etc/init.d/S81braille-shell").Data), `restart) "$0" stop ;;`)

	// A script is found by being its interpreter's first argument, never by the interpreter.
	dir = bootRecipe(t, "entry: true", "\n  - uses: boot")
	edit(t, dir, "exec: /opt/bin/bread-app-run /opt/lib/braille-shell/braille-shell --daemon",
		"exec: /opt/bin/bread-app-run /opt/bin/python3 -u /opt/lib/braille-shell/braille-shell --daemon")
	buildFails(t, dir, "the menu's exec runs /opt/bin/python3, which this package doesn't install")
	edit(t, dir, "  - uses: boot", "  - uses: boot\n    with: {program: /opt/lib/braille-shell/braille-shell}")
	_, ipk = buildDir(t, dir)
	hook = dataFile(t, ipk, "opt/etc/init.d/S81braille-shell")
	if strings.Contains(string(hook.Data), "start-stop-daemon") {
		t.Errorf("a script is matched by its executable, the interpreter:\n%s", hook.Data)
	}
	stopsOnly(t, string(hook.Data), map[string]bool{
		"/opt/bin/python3 -u /opt/lib/braille-shell/braille-shell --daemon":           true,
		"/opt/bin/python3 /opt/lib/other/app.py":                                      false,
		"/opt/bin/python3 /opt/lib/other/app.py /opt/lib/braille-shell/braille-shell": false,
		"/opt/bin/python3": false,
	})

	for name, c := range map[string]struct{ menu, boot, want string }{
		"no launcher":   {"entry: false", "\n  - uses: boot", "has no launcher to start at boot"},
		"before menu":   {"entry: true", "", "put it after the menu step"},
		"unknown start": {"entry: true", "\n  - uses: boot\n    with: {start: always}", `start "always" is not valid`},
		"bad order":     {"entry: true", "\n  - uses: boot\n    with: {order: \"8\"}", `order "8" is not valid`},
		"bad program":   {"entry: true", "\n  - uses: boot\n    with: {program: braille-shell}", `program "braille-shell" is not valid`},
		"not packaged":  {"entry: true", "\n  - uses: boot\n    with: {program: /opt/bin/python3}", "program /opt/bin/python3 is not in the package"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := bootRecipe(t, c.menu, c.boot)
			if name == "before menu" {
				edit(t, dir, "  - uses: menu\n", "  - uses: boot\n  - uses: menu\n")
			}
			buildFails(t, dir, c.want)
		})
	}
}

// stopsOnly runs the hook's pids function over fake processes, each a command line, and checks
// which it would stop.
func stopsOnly(t *testing.T, hook string, procs map[string]bool) {
	t.Helper()
	fns := hook[strings.Index(hook, "pids() {"):strings.Index(hook, "running() {")]
	root := t.TempDir()
	want := map[string]bool{}
	i := 100
	for cmdline, stop := range procs {
		i++
		pid := strconv.Itoa(i)
		if err := os.MkdirAll(filepath.Join(root, pid), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, pid, "cmdline"), []byte(strings.ReplaceAll(cmdline, " ", "\x00")+"\x00"), 0o644); err != nil {
			t.Fatal(err)
		}
		if stop {
			want[pid] = true
		}
	}
	fns = strings.ReplaceAll(fns, "/proc/", root+"/")
	// Its status is the last process's, which callers ignore.
	out, _ := exec.Command("sh", "-c", fns+"pids").CombinedOutput()
	got := map[string]bool{}
	for _, pid := range strings.Fields(string(out)) {
		got[pid] = true
	}
	if len(got) != len(want) {
		t.Errorf("pids = %v, want %v (%v)", got, want, procs)
	}
	for pid := range want {
		if !got[pid] {
			t.Errorf("pids = %v, want %v (%v)", got, want, procs)
		}
	}
}

func TestMenuEntry(t *testing.T) {
	dir := copyRecipe(t, "braille-shell")
	edit(t, dir, "entry: false", "entry: true")
	_, ipk := buildDir(t, dir)
	contains(t, "registry", string(dataFile(t, ipk, "opt/etc/bread-menu/apps.d/braille-shell.conf").Data), "menu=braille shell\n")
	contains(t, "control", string(ipk.controlFile("control").Data), "bread-menuext (>= 0.3-1)")
	contains(t, "postinst", script(t, ipk, "postinst"), "the menu entry is added at the next boot")
}

func TestDeterministic(t *testing.T) {
	var outputs [2][]byte
	for i := range outputs {
		out, _ := build(t, "braille-shell")
		outputs[i], _ = os.ReadFile(out)
	}
	if !bytes.Equal(outputs[0], outputs[1]) {
		t.Error("two builds of the same recipe differ")
	}
}

// ---- boot-hook: files outside /opt, symlinks, checksums ---------------

func TestBootHook(t *testing.T) {
	_, ipk := build(t, "boot-hook")
	if f := dataFile(t, ipk, "etc/init.d/S61boot-hook"); f.Mode != 0o755 {
		t.Errorf("boot hook mode %o", f.Mode)
	}
	link := dataFile(t, ipk, "opt/bin/boot-hook")
	if link.Link != "../lib/boot-hook/boot-hook.sh" || len(link.Data) != 0 {
		t.Errorf("symlink = %+v", link)
	}
	// Relative paths, and no entry for the symlink or for the file itself.
	sums := string(dataFile(t, ipk, "opt/lib/boot-hook/SHA256SUMS").Data)
	contains(t, "SHA256SUMS", sums, "  etc/init.d/S61boot-hook\n", "  opt/lib/boot-hook/boot-hook.sh\n")
	if strings.Contains(sums, "opt/bin/boot-hook") || strings.Contains(sums, "SHA256SUMS") || strings.Contains(sums, "  /") {
		t.Errorf("SHA256SUMS:\n%s", sums)
	}
}

func TestInstallPathErrors(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"dotdot":        {"to: /etc/init.d/S61boot-hook", "to: /etc/../tmp/x", ".."},
		"relative":      {"to: /etc/init.d/S61boot-hook", "to: etc/init.d/S61boot-hook", "absolute"},
		"root":          {"to: /etc/init.d/S61boot-hook", "to: /", "root"},
		"file and link": {"path: /opt/bin/boot-hook", "path: /opt/lib/boot-hook/boot-hook.sh", "both a file and a symlink"},
		"empty target":  {"target: ../lib/boot-hook/boot-hook.sh", `target: ""`, "invalid symlink target"},
		"bad checksums": {"paths: relative", "paths: both", "relative or absolute"},
		"bad mode":      {`mode: "0755"}` + "\n  - uses: install", `mode: "rwx"}` + "\n  - uses: install", "invalid mode"},
	} {
		dir := copyRecipe(t, "boot-hook")
		edit(t, dir, c.old, c.new)
		t.Run(name, func(t *testing.T) { buildFails(t, dir, c.want) })
	}
}

// ---- tts-demo: speech engine, tree install, absolute checksums --------

func TestSpeechEngine(t *testing.T) {
	_, ipk := build(t, "tts-demo")
	control := string(ipk.controlFile("control").Data)
	contains(t, "control", control,
		"Depends: libc, bread-speech-runtime (>= 0.6-3)\n",
		"Suggests: enhanced-speech-settings (>= 0.6-3)\n",
		"URL: https://example.com/tts-demo\n", "Section: sound\n", "License: Apache-2.0\n")
	if strings.Contains(control, "Reboot-Required") {
		t.Error("tts-demo does not need a reboot")
	}
	// A directory installs as a tree, with the default mode for plain files.
	if f := dataFile(t, ipk, "opt/share/tts-demo/lang/en-US_ta.bin"); f.Mode != 0o644 {
		t.Errorf("voice file mode %o", f.Mode)
	}
	contains(t, "SHA256SUMS", string(dataFile(t, ipk, "opt/lib/tts-demo/SHA256SUMS").Data),
		"  /opt/lib/tts-demo/provider\n", "  /opt/share/tts-demo/lang/en-US_sg.bin\n")
	for _, name := range []string{"postinst", "postrm", "prerm"} {
		contains(t, name, script(t, ipk, name), "demo")
	}
	contains(t, "postinst", script(t, ipk, "postinst"), "Reopen Settings > Speech", "REBOOT REQUIRED")
	if strings.Contains(script(t, ipk, "postrm"), "Reopen Settings") {
		t.Error("postrm should only refresh the provider list")
	}
	if strings.Contains(script(t, ipk, "preinst"), "Reopen") {
		t.Error("preinst is only the target guard")
	}
}

func TestSpeechEngineManifestInEitherDirectory(t *testing.T) {
	dir := copyRecipe(t, "tts-demo")
	edit(t, dir, "to: /opt/share/nls-speech/synthesizers/demo.conf", "to: /opt/share/bread-speech/synthesizers/demo.conf")
	buildDir(t, dir)
	// One manifest only: a second in the other directory is refused.
	dir = copyRecipe(t, "tts-demo")
	edit(t, dir, "  - uses: speech-provider", "  - uses: install\n    with: {from: files/demo.conf, to: /opt/share/bread-speech/synthesizers/demo.conf}\n  - uses: speech-provider")
	buildFails(t, dir, "exactly one")
}

func TestSpeechEngineNeedsManifest(t *testing.T) {
	dir := copyRecipe(t, "tts-demo")
	edit(t, dir, "to: /opt/share/nls-speech/synthesizers/demo.conf", "to: /opt/share/demo.conf")
	buildFails(t, dir, "synthesizers/demo.conf")
}

func TestEntwareNeedsLibc(t *testing.T) {
	dir := copyRecipe(t, "tts-demo")
	edit(t, dir, "depends: [libc]", "depends: []")
	buildFails(t, dir, "libc")
}

// ---- feeds: arch all, target selector, scripts of its own -------------

func TestFeedsPackage(t *testing.T) {
	_, ipk := build(t, "feeds")
	contains(t, "control", string(ipk.controlFile("control").Data), "Architecture: all\n", "Bread-Targets: all\n")
	sel := string(dataFile(t, ipk, "opt/bin/bread-target").Data)
	contains(t, "selector", sel,
		"\nnls-ereader-3.1.0 _NLSBR20/NLS_eReader/3.1.0_build4432\n", "\n_NLSBR20 NLS eReader\n")
	if strings.Contains(sel, "@") {
		t.Errorf("placeholders left in the selector:\n%s", sel)
	}
	// Targets keep their order from targets.json: all comes first.
	if strings.Index(sel, "\nall ") > strings.Index(sel, "\nnls-ereader-3.0.1 ") {
		t.Errorf("targets are out of file order:\n%s", sel)
	}
	// No steps contribute scripts, so postinst and prerm are the package's own.
	post := script(t, ipk, "postinst")
	if !strings.HasPrefix(post, header) || !strings.HasSuffix(post, "echo 'feeds unchanged; run: bread-target update <url>' >&2\n") ||
		strings.Contains(post, "bread-menu") {
		t.Errorf("postinst:\n%s", post)
	}
	contains(t, "prerm", script(t, ipk, "prerm"), "upgrade) exit 0", "bread-target reset")
}

// ---- multi: a subpackage and a postrm --------------------------------

func TestSubpackage(t *testing.T) {
	outputs, err := Build(copyRecipe(t, "multi"), buildOpts(""))
	if err != nil {
		t.Fatal(err)
	}
	if len(outputs) != 2 {
		t.Fatalf("built %v", outputs)
	}
	read := func(i int) *IPK {
		data, _ := os.ReadFile(outputs[i])
		ipk, err := ParseIPK(data)
		if err != nil {
			t.Fatal(err)
		}
		return ipk
	}
	main, docs := read(0), read(1)
	if filepath.Base(outputs[1]) != "hello-docs_0.1-1_armv7-3.2.ipk" {
		t.Errorf("subpackage file name %s", outputs[1])
	}
	contains(t, "docs control", string(docs.controlFile("control").Data),
		"Package: hello-docs\n", "Section: doc\n", "Description: Documentation for hello.\n",
		"Bread-Targets: braille-reader-2.6.0\n")
	dataFile(t, docs, "opt/share/doc/hello/README.txt")
	for _, f := range main.Data {
		if strings.Contains(f.Name, "share/doc") {
			t.Errorf("main package contains %s", f.Name)
		}
	}
	// Scripts are matched by package: the main package's postrm and the docs postinst.
	contains(t, "main postrm", script(t, main, "postrm"), "rm -rf /opt/var/hello")
	if main.controlFile("postinst") != nil || docs.controlFile("postrm") != nil {
		t.Error("scripts leaked between the packages")
	}
	contains(t, "docs postinst", script(t, docs, "postinst"), "docs installed")
}

// ---- policies: nls-speech and mantis-info -----------------------------

func TestPolicyInBuild(t *testing.T) {
	_, ipk := build(t, "nls-speech")
	contains(t, "control", string(ipk.controlFile("control").Data), "Bread-Targets: nls-ereader-3.1.0\n", "Bread-Policy: nls\n")

	// The recipe, not the package name, decides the policy.
	dir := copyRecipe(t, "nls-speech")
	edit(t, dir, "targets: [nls-ereader-3.1.0]", "targets: [braille-reader-2.6.0]")
	buildFails(t, dir, "wider than policy nls")

	dir = copyRecipe(t, "nls-speech")
	edit(t, dir, "policy: nls", "policy: nope")
	buildFails(t, dir, `unknown policy "nope"`)

	// Without a policy line the same package may target anything.
	dir = copyRecipe(t, "nls-speech")
	edit(t, dir, "  policy: nls\n", "")
	edit(t, dir, "targets: [nls-ereader-3.1.0]", "targets: [braille-reader-2.6.0]")
	_, ipk = buildDir(t, dir)
	if strings.Contains(string(ipk.controlFile("control").Data), "Bread-Policy") {
		t.Error("no policy was declared")
	}

	dir = copyRecipe(t, "nls-speech")
	edit(t, dir, "name: nls-speech", "name: tts-openevv")
	buildFails(t, dir, "retired")

	_, ipk = build(t, "mantis-info")
	contains(t, "control", string(ipk.controlFile("control").Data), "Bread-Policy: mantis\n")
}

func TestPolicy(t *testing.T) {
	tg, err := LoadTargets(targetsFile)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		pkg     string
		targets []string
		policy  string
		control string
		want    string // an error substring, or empty for success
	}{
		"retired name":     {"TTS-OpenEVV", nil, "", "", "retired"},
		"retired provides": {"x", nil, "", "Provides: foo, tts-openevv (= 1)\n", "retired package tts-openevv"},
		"retired replaces": {"x", nil, "", "Replaces: tts-openevv\n", "retired package tts-openevv"},
		"no policy":        {"x", []string{"braille-reader-2.6.0"}, "", "Conflicts: unrelated\n", ""},
		"unknown policy":   {"x", []string{"mantis-2.6.0"}, "nope", "", "unknown policy"},
		"no targets":       {"x", nil, "nls", "", "needs the package to name targets"},
		"nls ok":           {"x", []string{"nls-ereader-3.1.0", "nls-ereader-3.0.1"}, "nls", "", ""},
		"nls, any model":   {"x", []string{"braille-reader-2.6.0"}, "nls", "", "models (matches any)"},
		"aph covers both":  {"x", []string{"chameleon-2.6.0", "mantis-2.6.0"}, "aph", "", ""},
		"aph, not BI":      {"x", []string{"mantis-2.6.0", "bi20x-2.6.0"}, "aph", "", "models (_HWBI20)"},
		"humanware ok":     {"x", []string{"bi20x-2.6.0", "bi40x-2.6.0"}, "humanware", "", ""},
		"humanware, APH":   {"x", []string{"mantis-2.6.0"}, "humanware", "", "models (_APHQT40)"},
		"bi40x only":       {"x", []string{"bi20x-2.6.0"}, "bi40x", "", "models (_HWBI20)"},
		"chameleon only":   {"x", []string{"chameleon-2.6.0"}, "chameleon", "", ""},
		"mantis any fw":    {"x", []string{"mantis-any"}, "mantis", "", ""},
		"firmware locked":  {"x", []string{"mantis-2.6.0"}, "mantis-fw", "", ""},
		"firmware any":     {"x", []string{"mantis-any"}, "mantis-fw", "", "versions (matches any)"},
	} {
		err := tg.CheckPackage(c.pkg, c.targets, c.policy, ParseControl(c.control))
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: unexpected error %v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

func TestPolicyDefinitionsAreChecked(t *testing.T) {
	for name, c := range map[string]struct {
		policy map[string]any
		want   string
	}{
		"limits nothing":  {map[string]any{"description": "x"}, "must limit"},
		"unknown model":   {map[string]any{"models": []string{"_NOPE"}}, "not a known model"},
		"unknown product": {map[string]any{"products": []string{"Nope"}}, "not a known product"},
		"bad version":     {map[string]any{"versions": []string{"1 2"}}, "invalid version"},
	} {
		data, _ := os.ReadFile(targetsFile)
		var doc map[string]any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		doc["policies"].(map[string]any)["broken"] = c.policy
		out, _ := json.Marshal(doc)
		path := filepath.Join(t.TempDir(), "targets.json")
		os.WriteFile(path, out, 0o644)
		if _, err := LoadTargets(path); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

// ---- feed, index, stamp, lint ----------------------------------------

func TestFeed(t *testing.T) {
	tg, err := LoadTargets(targetsFile)
	if err != nil {
		t.Fatal(err)
	}
	dist := t.TempDir()
	for _, name := range []string{"braille-shell", "boot-hook", "tts-demo", "feeds", "multi", "nls-speech", "mantis-info"} {
		if _, err := Build(copyRecipe(t, name), buildOpts(dist)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	out := filepath.Join(t.TempDir(), "feeds")
	if err := Feed(out, []string{dist}, tg); err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string][]string{
		"all":                  {"feeds"},
		"braille-reader-2.6.0": {"boot-hook", "braille-shell", "hello", "hello-docs"},
		"nls-ereader-3.0.1":    {"braille-shell", "tts-demo"},
		"nls-ereader-3.1.0":    {"braille-shell", "nls-speech", "tts-demo"},
		"mantis-2.6.0":         {"mantis-info"},
		"bi40x-2.6.0":          nil,
	} {
		listing, err := os.ReadFile(filepath.Join(out, target, "Packages"))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range ParseControlStanzas(string(listing)) {
			got = append(got, FieldValue(f, "Package"))
			file := FieldValue(f, "Filename")
			if data, err := os.ReadFile(filepath.Join(out, target, file)); err != nil || sum(data) != FieldValue(f, "SHA256sum") {
				t.Errorf("%s/%s is missing or does not match its SHA256sum", target, file)
			}
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("feed %s lists %v, want %v", target, got, want)
		}
		if _, err := os.Stat(filepath.Join(out, target, "Packages.gz")); err != nil {
			t.Errorf("%s: no Packages.gz", target)
		}
	}
	index, _ := os.ReadFile(filepath.Join(out, "index.json"))
	contains(t, "index.json", string(index), `"tts-demo"`, `"description": "Braille Reader 2.6.0 build 5120 on any model"`,
		`"version": "1.1-4"`)

	// Rebuilding replaces the feed; a directory that is not a feed is refused.
	if err := Feed(out, []string{dist}, tg); err != nil {
		t.Errorf("rebuild: %v", err)
	}
	foreign := t.TempDir()
	os.WriteFile(filepath.Join(foreign, "keep.txt"), []byte("x"), 0o644)
	if err := Feed(foreign, []string{dist}, tg); err == nil || !strings.Contains(err.Error(), "not a generated feed") {
		t.Errorf("foreign dir: %v", err)
	}
	// A package with no Bread-Targets, or two versions of one package, is refused.
	bare, _ := WriteIPK([]File{{Name: "control", Mode: 0o644, Data: []byte("Package: bare\nVersion: 1\nArchitecture: all\n")}}, nil)
	bareFile := filepath.Join(t.TempDir(), "bare_1_all.ipk")
	os.WriteFile(bareFile, bare, 0o644)
	if err := Feed(filepath.Join(t.TempDir(), "f"), []string{bareFile}, tg); err == nil || !strings.Contains(err.Error(), "Bread-Targets") {
		t.Errorf("bare package: %v", err)
	}
	first := filepath.Join(dist, "feeds_1.2-2_all.ipk")
	copyOf := filepath.Join(t.TempDir(), "feeds_1.3-1_all.ipk")
	data, _ := os.ReadFile(first)
	os.WriteFile(copyOf, data, 0o644)
	if err := Feed(filepath.Join(t.TempDir(), "f"), []string{first, copyOf}, tg); err == nil || !strings.Contains(err.Error(), "one version of each package") {
		t.Errorf("duplicate package: %v", err)
	}
}

func TestFeedNewest(t *testing.T) {
	tg, err := LoadTargets(targetsFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := t.TempDir()
	write := func(version string) string {
		control := strings.Join([]string{"Package: demo", "Version: " + version, "Architecture: all", "Bread-Targets: all", ""}, "\n")
		data, err := WriteIPK([]File{{Name: "control", Mode: 0o644, Data: []byte(control)}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(pool, "demo_"+version+"_all.ipk")
		os.WriteFile(file, data, 0o644)
		return file
	}
	// 1.10-1 is newer than 1.9-2 and 1.9-10 is newer than 1.9-2, which a text sort gets wrong.
	files := []string{write("1.9-2"), write("1.10-1"), write("1.9-10")}
	out := filepath.Join(t.TempDir(), "feeds")
	if err := Feed(out, files, tg); err == nil || !strings.Contains(err.Error(), "one version of each package") {
		t.Fatalf("without Newest: %v", err)
	}
	if err := FeedWith(out, files, tg, FeedOptions{Newest: true}); err != nil {
		t.Fatal(err)
	}
	listing, _ := os.ReadFile(filepath.Join(out, "all", "Packages"))
	stanzas := ParseControlStanzas(string(listing))
	if len(stanzas) != 1 || FieldValue(stanzas[0], "Version") != "1.10-1" {
		t.Errorf("all lists %v, want only demo 1.10-1", stanzas)
	}
	for _, old := range []string{"demo_1.9-2_all.ipk", "demo_1.9-10_all.ipk"} {
		if _, err := os.Stat(filepath.Join(out, "all", old)); err == nil {
			t.Errorf("%s is in the feed", old)
		}
	}
	// The same version twice is still an error.
	again := filepath.Join(t.TempDir(), "demo_1.10-1_all.ipk")
	data, _ := os.ReadFile(files[1])
	os.WriteFile(again, data, 0o644)
	if err := FeedWith(filepath.Join(t.TempDir(), "f"), []string{files[1], again}, tg, FeedOptions{Newest: true}); err == nil || !strings.Contains(err.Error(), "both demo 1.10-1") {
		t.Errorf("same version twice: %v", err)
	}
}

func TestFeedVirtualDepends(t *testing.T) {
	feed := filepath.Join(t.TempDir(), "Packages")
	os.WriteFile(feed, []byte("Package: nls-speech\nVersion: 0.6-7\nProvides: bread-speech-runtime\n\n"+
		"Package: bread-speech-common\nVersion: 0.6-4\n"), 0o644)
	idx, err := loadFeeds([]string{feed})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, op, version string
		want              bool
	}{
		{"bread-speech-runtime", "", "", true},
		{"bread-speech-runtime", ">=", "0.6-3", true},
		{"bread-speech-runtime", ">=", "0.7-1", false},
		{"bread-speech-common", ">=", "0.6-4", true},
		{"bread-speech-common", ">>", "0.6-4", false},
	} {
		if got := idx.provides(c.name, c.op, c.version); got != c.want {
			t.Errorf("provides(%s %s %s) = %v, want %v", c.name, c.op, c.version, got, c.want)
		}
	}
}

func TestIndexAndFeedLint(t *testing.T) {
	out, _ := build(t, "braille-shell")
	feed := filepath.Dir(out)
	if err := Index(feed); err != nil {
		t.Fatal(err)
	}
	packages, _ := os.ReadFile(filepath.Join(feed, "Packages"))
	contains(t, "Packages", string(packages), "Package: braille-shell\n", "Filename: braille-shell_0.2-2_armv7-3.2.ipk\n",
		"SHA256sum: ", "Bread-Targets: ")
	// Lint with the feed: the same version is not higher than the published one,
	// and the runtime and menuext dependencies are not in this feed.
	problems, err := LintFile(out, LintOptions{Feeds: []string{feed}})
	all := strings.Join(problems, "; ")
	if err != nil || !strings.Contains(all, "not higher") || !strings.Contains(all, "bread-menuext >= 0.3-1 does not resolve") {
		t.Errorf("feed lint = %v, %v", problems, err)
	}
}

func TestStamp(t *testing.T) {
	tg, err := LoadTargets(targetsFile)
	if err != nil {
		t.Fatal(err)
	}
	// A foreign package with its own preinst and a symlink.
	dataGz, _ := tarGz([]File{
		{Name: "opt/share/foreign/x", Mode: 0o644, Data: []byte("x")},
		{Name: "opt/bin/foreign", Mode: 0o777, Link: "../share/foreign/x"}})
	foreign, err := WriteIPKRaw([]File{
		{Name: "control", Mode: 0o644, Data: []byte("Package: foreign\nVersion: 1-1\nArchitecture: all\nLicense: MIT\nDescription: x\n")},
		{Name: "preinst", Mode: 0o755, Data: []byte("#!/bin/sh\necho own-preinst\n")}}, dataGz)
	if err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(t.TempDir(), "foreign_1-1_all.ipk")
	os.WriteFile(in, foreign, 0o644)
	if err := Stamp(in, "", []string{"nls-ereader-3.1.0"}, "nls", tg); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(in)
	ipk, err := ParseIPK(data)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, "control", string(ipk.controlFile("control").Data), "Bread-Targets: nls-ereader-3.1.0", "Bread-Policy: nls")
	contains(t, "preinst", script(t, ipk, "preinst"), ") || exit $?\n#!/bin/sh\necho own-preinst\n", "_NLSBR20/NLS_eReader/3.1.0_build4432")
	if string(dataFile(t, ipk, "opt/share/foreign/x").Data) != "x" || dataFile(t, ipk, "opt/bin/foreign").Link != "../share/foreign/x" {
		t.Error("stamping changed the data archive")
	}
	if err := Stamp(in, "", []string{"nls-ereader-3.1.0"}, "nls", tg); err == nil || !strings.Contains(err.Error(), "already stamped") {
		t.Errorf("second stamp: %v", err)
	}
	// Policy applies to stamping too.
	restricted, _ := WriteIPK([]File{{Name: "control", Mode: 0o644, Data: []byte("Package: anything\nVersion: 1\nArchitecture: all\n")}}, nil)
	file := filepath.Join(t.TempDir(), "anything_1_all.ipk")
	os.WriteFile(file, restricted, 0o644)
	if err := Stamp(file, "", []string{"braille-reader-2.6.0"}, "nls", tg); err == nil || !strings.Contains(err.Error(), "wider than policy nls") {
		t.Errorf("policy at stamp time: %v", err)
	}
}

func TestLintProblems(t *testing.T) {
	ipk, err := WriteIPK([]File{
		{Name: "control", Mode: 0o644, Data: []byte("Package: bad\nVersion: 1\nArchitecture: x86\n")},
		{Name: "postinst", Mode: 0o644, Data: []byte("echo hi\n")}},
		[]File{{Name: "usr/bin/tool", Mode: 0o755, Data: []byte("x")}})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "bad.ipk")
	os.WriteFile(file, ipk, 0o644)
	problems, err := LintFile(file, LintOptions{})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(problems, "\n")
	contains(t, "lint output", joined, "Architecture", "no License", "postinst is not executable", "postinst must start")
	ipk, _ = WriteIPK([]File{
		{Name: "control", Mode: 0o644, Data: []byte("Package: conf\nVersion: 1\nArchitecture: all\nLicense: MIT\n")},
		{Name: "conffiles", Mode: 0o644, Data: []byte("/opt/etc/conf.conf\n/opt/etc/missing.conf\nopt/etc/relative.conf\n")}},
		[]File{{Name: "opt/etc/conf.conf", Mode: 0o644, Data: []byte("x")}})
	file = filepath.Join(t.TempDir(), "conf.ipk")
	os.WriteFile(file, ipk, 0o644)
	problems, _ = LintFile(file, LintOptions{})
	joined = strings.Join(problems, "\n")
	ipk, _ = WriteIPK([]File{{Name: "control", Mode: 0o644,
		Data: []byte("Package: new\nVersion: 1\nArchitecture: all\nLicense: MIT\nReplaces: old (<< 1)\n")}}, nil)
	file = filepath.Join(t.TempDir(), "new.ipk")
	os.WriteFile(file, ipk, 0o644)
	problems, _ = LintFile(file, LintOptions{})
	contains(t, "replaces lint", strings.Join(problems, "\n"), "Replaces has a version")
	ipk, _ = WriteIPK([]File{{Name: "control", Mode: 0o644,
		Data: []byte("Package: new\nVersion: 1\nArchitecture: all\nLicense: MIT\nReplaces: old, older\nProvides: thing (= 1)\n")}}, nil)
	file = filepath.Join(t.TempDir(), "new.ipk")
	os.WriteFile(file, ipk, 0o644)
	problems, _ = LintFile(file, LintOptions{})
	all := strings.Join(problems, "\n")
	contains(t, "provides lint", all, "Provides has a version (thing (= 1))")
	if strings.Contains(all, "Replaces") {
		t.Errorf("lint objected to plain Replaces names:\n%s", all)
	}
	contains(t, "conffiles lint", joined, "/opt/etc/missing.conf is not in the package", "opt/etc/relative.conf is not an absolute path")
	if strings.Contains(joined, "conf.conf is") {
		t.Errorf("lint rejected a valid conffile:\n%s", joined)
	}
	// Files may live anywhere on the reader.
	if strings.Contains(joined, "usr/bin/tool") {
		t.Errorf("lint should not object to /usr/bin/tool:\n%s", joined)
	}
	// With targets, policy findings are reported too.
	tg, _ := LoadTargets(targetsFile)
	bad, _ := WriteIPK([]File{{Name: "control", Mode: 0o644,
		Data: []byte("Package: anything\nVersion: 1\nArchitecture: all\nLicense: MIT\nBread-Targets: braille-reader-2.6.0\nBread-Policy: nls\n")}}, nil)
	file = filepath.Join(t.TempDir(), "anything_1_all.ipk")
	os.WriteFile(file, bad, 0o644)
	problems, _ = LintFile(file, LintOptions{Targets: tg})
	contains(t, "policy lint", strings.Join(problems, "\n"), "wider than policy nls")
}

// ---- other pieces ----------------------------------------------------

func TestVersionCompare(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.0-1", "1.0-2", -1}, {"1.10-1", "1.9-1", 1}, {"0.2-2", "0.2-2", 0},
		{"2025.11.05~80503d94-1", "2025.11.05-1", -1}, {"1:0.1-1", "9.9-9", 1},
		{"1.0", "1.0-1", -1}, {"1.0a-1", "1.0-1", 1},
	} {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func writeRecipe(t *testing.T, yaml string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const base = `package:
  name: demo
  version: "1.0-1"
  arch: armv7-3.2
  description: Demo.
  maintainer: Me
  license: MIT
  targets: [braille-reader-2.6.0]
`

func TestRecipeErrors(t *testing.T) {
	for name, c := range map[string]struct{ yaml, want string }{
		"unquoted version":  {strings.Replace(base, `"1.0-1"`, "1.0", 1), "quoted"},
		"unknown field":     {base + "bogus: 1\n", "bogus"},
		"missing license":   {strings.Replace(base, "license: MIT", "license: ''", 1), "license"},
		"bad arch":          {strings.Replace(base, "armv7-3.2", "x86", 1), "arch"},
		"entware w/o libc":  {strings.Replace(base, "arch: armv7-3.2", "arch: armv7-3.2\n  abi: entware", 1), "libc"},
		"firmware w/ libc":  {strings.Replace(base, "arch: armv7-3.2", "arch: armv7-3.2\n  abi: firmware\n  depends: [libc]", 1), "libc"},
		"unknown step":      {base + "pipeline:\n  - uses: nope\n", "no step called"},
		"both runs & uses":  {base + "pipeline:\n  - runs: x\n    uses: install\n", "and not both"},
		"bad depend":        {strings.Replace(base, "arch: armv7-3.2", "arch: armv7-3.2\n  depends: ['a >> ']", 1), "dependency"},
		"relative conffile": {strings.Replace(base, "arch: armv7-3.2", "arch: armv7-3.2\n  conffiles: [opt/etc/a.conf]", 1), "absolute path"},
		"unclean conffile":  {strings.Replace(base, "arch: armv7-3.2", "arch: armv7-3.2\n  conffiles: [/opt/etc/../a.conf]", 1), "absolute path"},
		"twice conffile":    {strings.Replace(base, "arch: armv7-3.2", "arch: armv7-3.2\n  conffiles: [/a.conf, /a.conf]", 1), "listed twice"},
	} {
		_, err := LoadRecipe(writeRecipe(t, c.yaml))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
	if _, err := LoadRecipe(writeRecipe(t, base)); err != nil {
		t.Errorf("valid recipe rejected: %v", err)
	}
}

func TestRelationFields(t *testing.T) {
	dir := copyRecipe(t, "multi")
	edit(t, dir, "  targets: [braille-reader-2.6.0]", "  targets: [braille-reader-2.6.0]\n"+
		"  suggests: [hello-extras >= 1.0-1]\n  provides: [greeter, hello-core]\n  replaces: [hello-old]\n"+
		"  conflicts: [hello-legacy <= 0.5-2]\n  source: https://example.com/sources/hello-0.1-1.tar.gz")
	outputs, err := Build(dir, buildOpts(""))
	if err != nil {
		t.Fatal(err)
	}
	var main, docs *IPK
	for _, o := range outputs {
		data, _ := os.ReadFile(o)
		ipk, err := ParseIPK(data)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(filepath.Base(o), "hello-docs") {
			docs = ipk
		} else {
			main = ipk
		}
	}
	contains(t, "control", string(main.controlFile("control").Data),
		"Suggests: hello-extras (>= 1.0-1)\n", "Provides: greeter, hello-core\n", "Replaces: hello-old\n",
		"Conflicts: hello-legacy (<= 0.5-2)\n", "Source: https://example.com/sources/hello-0.1-1.tar.gz\n")
	for _, f := range []string{"Suggests", "Provides", "Replaces", "Conflicts"} {
		if strings.Contains(string(docs.controlFile("control").Data), f+":") {
			t.Errorf("subpackage inherited %s", f)
		}
	}
}

func TestRelationErrors(t *testing.T) {
	for name, c := range map[string]struct{ extra, want string }{
		"provides itself":    {"  provides: [demo]\n", "provides"},
		"bad conflicts":      {"  conflicts: ['Bad Name']\n", "conflicts"},
		"versioned replaces": {"  replaces: [old <= 1.0-1]\n", "opkg ignores versions in Replaces"},
		"http source":        {"  source: http://example.com/x.tar.gz\n", "https://"},
	} {
		_, err := LoadRecipe(writeRecipe(t, base+c.extra))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

func TestSourceStrip(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range []struct{ name, body string }{{"proj-1.0/", ""}, {"proj-1.0/lib/a.c", "a"}, {"top.txt", "t"}} {
		h := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if strings.HasSuffix(e.name, "/") {
			h.Typeflag, h.Mode = tar.TypeDir, 0o755
		}
		tw.WriteHeader(h)
		tw.Write([]byte(e.body))
	}
	tw.Close()
	gz.Close()
	dest := t.TempDir()
	if err := extractTarGz(buf.Bytes(), dest, 1); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "lib", "a.c")); err != nil || string(b) != "a" {
		t.Errorf("strip 1 did not remove the top directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "top.txt")); err == nil {
		t.Error("an entry with nothing left after stripping should be skipped")
	}
	plain := t.TempDir()
	if err := extractTarGz(buf.Bytes(), plain, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(plain, "proj-1.0", "lib", "a.c")); err != nil {
		t.Errorf("strip 0 must keep the layout: %v", err)
	}
}

// TestSourceDirAndFileURL fetches two file:// tarballs into separate
// directories, each with its top directory stripped.
func TestSourceDirAndFileURL(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("BREADPKG_CACHE", cache)
	mk := func(top, file, body string) (string, string) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: top + "/" + file, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
		tw.Close()
		gz.Close()
		p := filepath.Join(t.TempDir(), top+".tar.gz")
		os.WriteFile(p, buf.Bytes(), 0o644)
		u := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(p), "/")}
		return u.String(), sum(buf.Bytes())
	}
	u1, h1 := mk("glue-1.0", "build.sh", "one")
	u2, h2 := mk("upstream-abc", "lib.c", "two")
	r := &Recipe{Sources: []Source{
		{URL: u1, SHA256: QuotedString(h1), Strip: 1, Dir: "glue"},
		{URL: u2, SHA256: QuotedString(h2), Strip: 1, Dir: "upstream"}}}
	src := t.TempDir()
	if _, err := FetchSources(r, src); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{"glue/build.sh": "one", "upstream/lib.c": "two"} {
		if b, err := os.ReadFile(filepath.Join(src, filepath.FromSlash(file))); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v", file, b, err)
		}
	}
	for _, bad := range []string{"/abs", "../up", "a/../b", "."} {
		_, err := LoadRecipe(writeRecipe(t, base+"sources:\n  - url: https://example.com/x.tar.gz\n    sha256: \"\"\n    dir: "+bad+"\n"))
		if err == nil || !strings.Contains(err.Error(), "dir") {
			t.Errorf("dir %q: err = %v", bad, err)
		}
	}
}

func TestChecksumAndFetch(t *testing.T) {
	payload := []byte("hello source\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(payload) }))
	defer srv.Close()
	t.Setenv("BREADPKG_CACHE", t.TempDir())

	dir := copyRecipe(t, "multi")
	yaml, _ := os.ReadFile(filepath.Join(dir, "package.yaml"))
	withSource := "# keep this comment\nsources:\n  - url: " + srv.URL + "/hello.txt\n    sha256: \"\"\n" + string(yaml)
	os.WriteFile(filepath.Join(dir, "package.yaml"), []byte(withSource), 0o644)
	buildFails(t, dir, "no sha256")
	if err := Checksum(dir); err != nil {
		t.Fatal(err)
	}
	updated, _ := os.ReadFile(filepath.Join(dir, "package.yaml"))
	if !strings.Contains(string(updated), fmt.Sprintf("sha256: %q", sum(payload))) || !strings.HasPrefix(string(updated), "# keep this comment") {
		t.Errorf("checksum did not update in place:\n%s", updated)
	}
	if _, err := Build(dir, buildOpts("")); err != nil {
		t.Fatalf("build after checksum: %v", err)
	}
	// A wrong hash must fail.
	wrong := strings.Replace(string(updated), sum(payload), strings.Repeat("0", 64), 1)
	os.WriteFile(filepath.Join(dir, "package.yaml"), []byte(wrong), 0o644)
	t.Setenv("BREADPKG_CACHE", t.TempDir())
	buildFails(t, dir, "sha256")
}
