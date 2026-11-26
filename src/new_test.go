package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fakeELF is the smallest file debug/elf accepts: a 32-bit little-endian
// executable header and nothing else. It is enough to tell ARM from x86.
func fakeELF(machine uint16, flags uint32) []byte {
	h := make([]byte, 52)
	copy(h, "\x7fELF")
	h[4], h[5], h[6] = 1, 1, 1 // 32-bit, little-endian, version 1
	binary.LittleEndian.PutUint16(h[16:], 2)
	binary.LittleEndian.PutUint16(h[18:], machine)
	binary.LittleEndian.PutUint32(h[20:], 1)
	binary.LittleEndian.PutUint32(h[36:], flags)
	binary.LittleEndian.PutUint16(h[40:], 52)
	binary.LittleEndian.PutUint16(h[42:], 32)
	binary.LittleEndian.PutUint16(h[46:], 40)
	return h
}

func armProgram() []byte { return fakeELF(40, 0x05000400) }

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

const mitText = "MIT License\n\nPermission is hereby granted, free of charge, to any person obtaining a copy\n"

// newDir returns a directory holding a finished program: an ARM program, a
// boot hook, a menu registry file, a license and a build script.
func newDir(t *testing.T) string {
	dir := filepath.Join(t.TempDir(), "hello-app")
	writeFiles(t, dir, map[string]string{
		"hello":    string(armProgram()),
		"S80hello": "#!/bin/sh\necho start\n",
		"hello.conf": "id=2001\napp_id=org.bread.menutest.2001\nname=hello app\n" +
			"exec=/opt/bin/bread-app-run /opt/lib/hello/hello --daemon\nmenu=hello app\nservice=hello\n",
		"LICENSE":   mitText,
		"build.sh":  "#!/bin/sh\necho building\n",
		"main.c":    "int main(void){return 0;}\n",
		"README.md": "# hello\n",
		"x86tool":   string(fakeELF(3, 0)),
	})
	return dir
}

func TestDetect(t *testing.T) {
	d, err := Detect(newDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Programs) != 1 || d.Programs[0].Path != "hello" {
		t.Errorf("programs = %v", d.Programs)
	}
	if len(d.BootHooks) != 1 || d.BootHooks[0].Path != "S80hello" {
		t.Errorf("boot hooks = %v", d.BootHooks)
	}
	if d.Menu == nil || d.Menu.ID != 2001 || d.Menu.Service != "hello" || !d.Menu.Entry {
		t.Errorf("menu = %+v", d.Menu)
	}
	if d.License != "MIT" || d.Build != "sh build.sh" {
		t.Errorf("license %q, build %q", d.License, d.Build)
	}
	if len(d.Skipped) != 1 || d.Skipped[0].Path != "x86tool" {
		t.Errorf("skipped = %v", d.Skipped)
	}
	// Source code, docs and the build script are not packaged.
	if len(d.Scripts) != 0 {
		t.Errorf("scripts = %v", d.Scripts)
	}
	text := d.describe()
	contains(t, "description", text, "program", "boot hook", "registers activity 2001", "MIT", "will run: sh build.sh", "skipped")
}

// A registry file may leave id out; the recipe then does too. One without an
// app_id is not a registry file bread-menu would accept, so it is not detected.
func TestDetectMenuWithoutID(t *testing.T) {
	newFrom := func(conf string) (string, string) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "notes")
		writeFiles(t, dir, map[string]string{"notes": string(armProgram()), "notes.conf": conf, "LICENSE": mitText})
		tg, _ := LoadTargets(targetsFile)
		var out bytes.Buffer
		if err := New(NewOptions{Dir: dir, Targets: tg}, strings.NewReader(""), &out); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		recipe, _ := os.ReadFile(filepath.Join(dir, "package.yaml"))
		return out.String(), string(recipe)
	}

	// No id: the recipe leaves it out too, and an app_id that YAML would read
	// as something else (here, null) is quoted.
	out, recipe := newFrom("app_id=null\nname=notes\nexec=/opt/bin/bread-app-run /opt/lib/notes/notes\nmenu=notes\nservice=notes\n")
	contains(t, "output", out, "the reader picks its activity number")
	contains(t, "recipe", recipe, `app_id: "null"`)
	if regexp.MustCompile(`(?m)^\s+id: `).MatchString(recipe) {
		t.Errorf("recipe has an id:\n%s", recipe)
	}
	if strings.Contains(out, "registers activity") {
		t.Errorf("output names an activity:\n%s", out)
	}

	// The file types it opens are kept.
	_, recipe = newFrom("app_id=org.yourname.notes\nname=notes\nexec=/opt/lib/notes/notes\nextensions=.txt|.brf\nextensions_mode=override\nservice=notes\n")
	contains(t, "recipe", recipe, `extensions: [".txt", ".brf"]`, "extensions_mode: override")

	// An unusable id is left out, with a note saying so.
	_, recipe = newFrom("id=abc\napp_id=org.yourname.notes\nexec=/opt/lib/notes/notes\nservice=notes\n")
	contains(t, "recipe", recipe, "app_id: org.yourname.notes", "Check: notes.conf has id=abc, which is not a number from 100 to 65535")

	// A registry file without app_id gets no menu step, and a note.
	_, recipe = newFrom("id=2001\nname=old\nexec=/opt/lib/notes/notes\nservice=notes\n")
	contains(t, "recipe", recipe, "Check: notes.conf looks like a menu registry file but has no app_id")
	if strings.Contains(recipe, "uses: menu") {
		t.Errorf("a registry file without app_id became a menu step:\n%s", recipe)
	}
}

func TestYAMLText(t *testing.T) {
	for in, want := range map[string]string{
		"org.yourname.notes": "org.yourname.notes",
		"hello app":          "hello app",
		"null":               `"null"`,
		"true":               `"true"`,
		"2048":               `"2048"`,
		"a: b":               `"a: b"`,
	} {
		if got := yamlText(in); got != want {
			t.Errorf("yamlText(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestDetectTreeAndNothing(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"opt/bin/tool": "#!/bin/sh\n", "opt/share/doc/x": "x", "notes.txt": "ignored"})
	d, _ := Detect(dir)
	if len(d.Trees) != 1 || d.Trees[0].Path != "opt" || !strings.Contains(d.Trees[0].Note, "2 files") {
		t.Errorf("trees = %v", d.Trees)
	}
	empty := t.TempDir()
	writeFiles(t, empty, map[string]string{"README.md": "x", "main.go": "package main"})
	if d, _ := Detect(empty); !d.Empty() {
		t.Errorf("a directory with only docs and source should be empty: %+v", d)
	}
}

func TestELFNotes(t *testing.T) {
	if got := (elfInfo{interp: "/opt/lib/ld-linux-armhf.so.3"}).abiNote(); !strings.Contains(got, "Entware") {
		t.Errorf("note = %q", got)
	}
	if got := (elfInfo{interp: "/lib/ld-linux-armhf.so.3", firmware: true}).abiNote(); !strings.Contains(got, "reader's own") {
		t.Errorf("note = %q", got)
	}
}

// answers feeds scripted replies to the prompts.
func answers(lines ...string) *strings.Reader {
	return strings.NewReader(strings.Join(lines, "\n") + "\n")
}

func TestNewPackagesWhatItFinds(t *testing.T) {
	dir := newDir(t)
	tg, _ := LoadTargets(targetsFile)
	var out bytes.Buffer
	// Enter accepts: package what was found, name, version. Then a description,
	// the maintainer, "any reader" and the third firmware in the list.
	in := answers("", "", "", "Says hello", "", "1", "3")
	if err := New(NewOptions{Dir: dir, Interactive: true, Targets: tg}, in, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	contains(t, "output", out.String(), "Found in", "Package what I found?", "License: MIT (from LICENSE)", "Created package.yaml", "Then build it with")
	yamlText, _ := os.ReadFile(filepath.Join(dir, "package.yaml"))
	contains(t, "package.yaml", string(yamlText),
		"name: hello-app", "arch: armv7-3.2", "abi: firmware", "license: MIT", "description: Says hello",
		"- runs: sh build.sh", "from: hello, to: /opt/lib/hello/hello", // the path in the menu's exec line wins
		"from: S80hello, to: /opt/etc/init.d/S80hello", "id: 2001", "service: hello", "bread-app-runtime", "targets: [braille-reader-2.6.0]")
	if strings.Contains(string(yamlText), "entry: false") {
		t.Errorf("the registry had a menu line, so entry should stay on:\n%s", yamlText)
	}
	// It builds. The recipe's own build.sh needs a shell, so skip that step here.
	editFile := filepath.Join(dir, "package.yaml")
	data, _ := os.ReadFile(editFile)
	os.WriteFile(editFile, []byte(strings.Replace(string(data), "  - runs: sh build.sh\n", "", 1)), 0o644)
	_, ipk := buildDir(t, dir)
	dataFile(t, ipk, "opt/lib/hello/hello")
	dataFile(t, ipk, "opt/etc/init.d/S80hello")
	contains(t, "registry", string(dataFile(t, ipk, "opt/etc/bread-menu/apps.d/hello-app.conf").Data), "id=2001", "menu=hello app")
}

func TestNewDeclinesWhatItFinds(t *testing.T) {
	dir := newDir(t)
	writeFiles(t, dir, map[string]string{"hello-app": "#!/bin/sh\necho mine\n"})
	var out bytes.Buffer
	// "n" skips the offer; then the first package type (a script) is used.
	in := answers("n", "1", "", "", "A script", "", "", "1")
	if err := New(NewOptions{Dir: dir, Interactive: true}, in, &out); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "package.yaml"))
	contains(t, "package.yaml", string(data), "arch: all", "to: /opt/bin/hello-app")
	if strings.Contains(string(data), "S80hello") {
		t.Errorf("the declined files should not be packaged:\n%s", data)
	}
	// The stub does not overwrite the program that is already there.
	if prog, _ := os.ReadFile(filepath.Join(dir, "hello-app")); !strings.Contains(string(prog), "echo mine") {
		t.Error("a template stub replaced an existing file")
	}
}

func TestNewTemplates(t *testing.T) {
	tg, _ := LoadTargets(targetsFile)
	for _, c := range []struct {
		kind    string
		builds  bool
		contain []string
	}{
		{"script", true, []string{"arch: all", "to: /opt/bin/demo"}},
		{"boot-hook", true, []string{"arch: all", "to: /opt/etc/init.d/S80demo"}},
		{"speech-engine", true, []string{"abi: entware", "depends:\n    - libc", "uses: speech-provider", "paths: absolute", "synthesizers/demo.conf"}},
		{"app", false, []string{"abi: firmware", "bread-app-runtime", "uses: menu", "app_id: org.example.demo  # TODO", "service: demo", "  - uses: boot\n"}},
	} {
		dir := filepath.Join(t.TempDir(), "demo")
		var out bytes.Buffer
		if err := New(NewOptions{Dir: dir, Type: c.kind, Targets: tg}, strings.NewReader(""), &out); err != nil {
			t.Fatalf("%s: %v", c.kind, err)
		}
		data, _ := os.ReadFile(filepath.Join(dir, "package.yaml"))
		contains(t, c.kind+" recipe", string(data), c.contain...)
		if _, err := LoadRecipe(dir); err != nil {
			t.Errorf("%s: the new recipe does not load: %v", c.kind, err)
		}
		if c.builds {
			if _, err := Build(dir, buildOpts("")); err != nil {
				t.Errorf("%s: the new package does not build: %v", c.kind, err)
			}
		} else {
			// An app has work left: the TODO lines say so, and the build says what to fix.
			contains(t, "next steps", out.String(), "finish the lines marked TODO")
			buildFails(t, dir, `"dist/demo" does not exist`)
			writeFiles(t, dir, map[string]string{"dist/demo": "program"})
			buildFails(t, dir, "app_id org.example.demo is a placeholder")
		}
	}
}

func TestNewAskedQuestions(t *testing.T) {
	tg, _ := LoadTargets(targetsFile)
	dir := filepath.Join(t.TempDir(), "mantis-tool")
	var out bytes.Buffer
	// An app: type 2, then name, version, description, maintainer, license,
	// the menu label, an ID, a service, no menu entry. Then the Mantis policy
	// (number 7 in the sorted list) and the default firmware list.
	in := answers("2", "", "", "A tool", "", "", "Mantis Tool", "2100", "mantis_tool", "n", "7", "")
	if err := New(NewOptions{Dir: dir, Interactive: true, Targets: tg}, in, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	data, _ := os.ReadFile(filepath.Join(dir, "package.yaml"))
	contains(t, "package.yaml", string(data), "policy: mantis", "id: 2100", "entry: false", "name: Mantis Tool")
	// Only targets that fit the policy are offered, so the build accepts them.
	text := out.String()
	if strings.Contains(text, "nls-ereader-3.1.0:") && strings.Contains(text, "Which firmware") &&
		strings.Index(text, "nls-ereader-3.1.0:") > strings.Index(text, "Which firmware") {
		t.Errorf("an NLS target was offered under the Mantis policy:\n%s", text)
	}
	r, err := LoadRecipe(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := tg.CheckPackage(r.Package.Name, r.Package.Targets, r.Package.Policy, nil); err != nil {
		t.Errorf("the chosen targets break the chosen policy: %v", err)
	}
}

func TestNewFromURL(t *testing.T) {
	payload := []byte("not really a tarball\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(payload) }))
	defer srv.Close()
	t.Setenv("BREADPKG_CACHE", t.TempDir())
	dir := filepath.Join(t.TempDir(), "x")
	var out bytes.Buffer
	if err := New(NewOptions{Dir: dir, URL: srv.URL + "/svox-pico-1.2.tar.gz", Type: "script"}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "package.yaml"))
	contains(t, "package.yaml", string(data), "name: svox-pico", `version: "1.2-1"`, "sources:", sum(payload), "$srcdir")
	contains(t, "output", out.String(), "Downloaded")
}

func TestNewRefusesExistingRecipe(t *testing.T) {
	dir := copyRecipe(t, "multi")
	err := New(NewOptions{Dir: dir}, strings.NewReader(""), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "already has a package.yaml") {
		t.Errorf("err = %v", err)
	}
	if err := New(NewOptions{Dir: filepath.Join(t.TempDir(), "x"), Type: "nope"}, strings.NewReader(""), &bytes.Buffer{}); err == nil ||
		!strings.Contains(err.Error(), "Choose script, app") {
		t.Errorf("bad type: %v", err)
	}
}

// ---- errors and the build summary ------------------------------------------

func TestFriendlyErrors(t *testing.T) {
	for name, c := range map[string]struct{ yaml, want string }{
		"unknown field":  {base + "  licence: MIT\n", `"licence" is not a field of package. The fields are:`},
		"wrong type":     {strings.Replace(base, "targets: [braille-reader-2.6.0]", "targets: [braille-reader-2.6.0]\n  reboot-required: maybe", 1), `"maybe" should be true or false`},
		"tab":            {"package:\n\tname: x\n", "never tabs"},
		"quoted version": {strings.Replace(base, `"1.0-1"`, "1.0", 1), `must be quoted, for example version: "1.0-1"`},
		"missing field":  {strings.Replace(base, "  maintainer: Me\n", "", 1), "maintainer is required: add a line like maintainer"},
		"bad step name":  {base + "pipeline:\n  - uses: instal\n", "The steps are: boot, checksums, install"},
		"bad step field": {base + "pipeline:\n  - uses: install\n    with: {fromm: a, to: /opt/a}\n", `"fromm" is not a field of the install step`},
		"bad dependency": {strings.Replace(base, "arch: armv7-3.2", "arch: armv7-3.2\n  depends: ['bread app']", 1), "bread-app-runtime >= 0.2-3"},
		"bad arch":       {strings.Replace(base, "armv7-3.2", "arm", 1), "armv7-3.2 (for programs) or all"},
	} {
		dir := writeRecipe(t, c.yaml)
		_, err := LoadRecipe(dir)
		if name == "bad step field" {
			if err == nil {
				// The with block is decoded when the step runs.
				_, err = Build(dir, buildOpts(""))
			}
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
	if _, err := LoadRecipe(t.TempDir()); err == nil || !strings.Contains(err.Error(), "Run breadpkg new") {
		t.Errorf("missing recipe: %v", err)
	}
	if err := targetsFileError(os.ErrNotExist); !strings.Contains(err.Error(), "-targets path/to/targets.json") {
		t.Errorf("targets error: %v", err)
	}
	dir := copyRecipe(t, "boot-hook")
	edit(t, dir, "from: files/boot-hook.sh", "from: files/missing.sh")
	buildFails(t, dir, `"files/missing.sh" does not exist`)
	dir = copyRecipe(t, "boot-hook")
	edit(t, dir, "targets: [braille-reader-2.6.0]", "targets: [braille-reader]")
	buildFails(t, dir, "The targets are:")
}

func TestRunsFailureHints(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	for script, want := range map[string]string{"nonexistent-command-xyz": "was not found", "exit 3": "exit status 3"} {
		dir := writeRecipe(t, base+"pipeline:\n  - runs: "+script+"\n")
		buildFails(t, dir, want)
	}
}

func TestBuildSummary(t *testing.T) {
	var got []Summary
	opts := buildOpts("")
	opts.Report = func(s Summary) { got = append(got, s) }
	if _, err := Build(copyRecipe(t, "boot-hook"), opts); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("%d reports", len(got))
	}
	var out bytes.Buffer
	got[0].Print(&out, false)
	contains(t, "summary", out.String(),
		"Built boot-hook 0.1-1 for armv7-3.2", "Installs:  3 files", "and 1 symlink", "/etc/init.d/S61boot-hook",
		"/opt/bin/boot-hook -> ../lib/boot-hook/boot-hook.sh", "Works on:  Braille Reader 2.6.0 build 5120 on any model",
		"Scripts:   preinst (refuses to install on other firmware)")

	// A long file list is cut off unless -v is given.
	_, err := Build(copyRecipe(t, "tts-demo"), BuildOptions{TargetsFile: targetsFile, Report: func(s Summary) { got = append(got, s) }})
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	got[1].Print(&out, true)
	contains(t, "verbose summary", out.String(), "Needs:     libc, bread-speech-runtime", "/opt/share/tts-demo/lang/en-US_sg.bin")
	if strings.Contains(out.String(), "use -v") {
		t.Error("verbose output should list everything")
	}
	long := Summary{Name: "big", Version: "1", Arch: "all"}
	for i := 0; i < 12; i++ {
		long.Files = append(long.Files, File{Name: "opt/f" + string(rune('a'+i)), Mode: 0o644, Data: []byte("x")})
	}
	out.Reset()
	long.Print(&out, false)
	contains(t, "short summary", out.String(), "12 files", "... and 4 more (use -v to list them all)")
	if strings.Contains(out.String(), "opt/fl") {
		t.Error("the cut-off list should not show the last file")
	}
	out.Reset()
	long.Print(&out, true)
	if !strings.Contains(out.String(), "/opt/fl") || strings.Contains(out.String(), "use -v") {
		t.Errorf("verbose summary:\n%s", out.String())
	}
}

func TestNewTreeWithARMProgram(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "laid-out")
	writeFiles(t, dir, map[string]string{"opt/bin/prog": string(armProgram()), "opt/share/readme": "x"})
	if err := New(NewOptions{Dir: dir}, strings.NewReader(""), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "package.yaml"))
	contains(t, "package.yaml", string(data), "arch: armv7-3.2", "abi: firmware", "from: opt, to: /opt")
}

func TestSummaryShortensLongTargetLists(t *testing.T) {
	var out bytes.Buffer
	Summary{Name: "x", Version: "1", Arch: "all", Works: []string{"a", "b", "c", "d", "e", "f"}}.Print(&out, false)
	contains(t, "summary", out.String(), "Works on:  a; b; c; d; and 2 more")
}

// ---- the targets built into breadpkg ---------------------------------------

func TestBuiltinTargets(t *testing.T) {
	t.Setenv("BREADPKG_TARGETS", "")
	tg, data, err := ResolveTargets("")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, builtinTargets) {
		t.Error("with no file given, the built-in list should be used")
	}
	// The firmware openbread publishes today.
	for _, name := range []string{"all", "nls-ereader-3.0.1", "nls-ereader-3.1.0", "braille-reader-2.6.0"} {
		if _, ok := tg.Targets[name]; !ok {
			t.Errorf("built-in targets lack %s", name)
		}
	}
	// Policies name models that exist, and the retired list is there.
	for _, name := range []string{"nls", "aph", "chameleon", "mantis", "humanware", "bi20x", "bi40x"} {
		if _, ok := tg.Policies[name]; !ok {
			t.Errorf("built-in policies lack %s", name)
		}
	}
	if len(tg.Retired) == 0 {
		t.Error("no retired names")
	}
	// A file still overrides the built-in list.
	other, _, err := ResolveTargets(targetsFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := other.Targets["mantis-2.6.0"]; !ok {
		t.Error("-targets should replace the built-in list")
	}
	if _, _, err := ResolveTargets(filepath.Join(t.TempDir(), "missing.json")); err == nil || !strings.Contains(err.Error(), "-targets path/to/targets.json") {
		t.Errorf("missing file: %v", err)
	}
	// The BREADPKG_TARGETS variable works too.
	t.Setenv("BREADPKG_TARGETS", targetsFile)
	if viaEnv, _, _ := ResolveTargets(""); viaEnv == nil || viaEnv.Targets["mantis-2.6.0"].Description == "" {
		t.Error("BREADPKG_TARGETS was ignored")
	}
}

func TestBuildNeedsNoTargetsFile(t *testing.T) {
	t.Setenv("BREADPKG_TARGETS", "")
	dir := copyRecipe(t, "nls-speech")
	outputs, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	record, _ := os.ReadFile(strings.TrimSuffix(outputs[0], ".ipk") + ".build.json")
	contains(t, "build record", string(record), sum(builtinTargets))
	// The built-in policies apply: nls does not allow every model.
	edit(t, dir, "targets: [nls-ereader-3.1.0]", "targets: [braille-reader-2.6.0]")
	if _, err := Build(dir, BuildOptions{}); err == nil || !strings.Contains(err.Error(), "wider than policy nls") {
		t.Errorf("err = %v", err)
	}
}

func TestNewOffersOnlyUsablePolicies(t *testing.T) {
	tg, _, _ := ResolveTargets("")
	var out bytes.Buffer
	pl := &plan{}
	pr := &prompter{in: bufio.NewReader(strings.NewReader("\n\n")), out: &out, interactive: true}
	if err := pl.chooseReaders(tg, pr, &out); err != nil {
		t.Fatal(err)
	}
	// Only the NLS policy has a target that fits. Nothing yet is limited to the Mantis.
	contains(t, "prompt", out.String(), "NLS eReader hardware (policy nls)")
	if strings.Contains(out.String(), "Mantis") {
		t.Errorf("a policy no target satisfies was offered:\n%s", out.String())
	}
	if strings.Contains(out.String(), "all:") {
		t.Errorf("the bootstrap target should not be offered:\n%s", out.String())
	}
}

func TestDescribeTargets(t *testing.T) {
	tg, _, _ := ResolveTargets("")
	var out bytes.Buffer
	tg.Describe(&out)
	contains(t, "listing", out.String(), "Targets (the firmware a package supports):", "braille-reader-2.6.0", "Policies (hardware a package can be limited to):", "bi20x")
}

func TestTargetsFile(t *testing.T) {
	// The file that ships inside breadpkg is plain JSON, with no comments.
	var doc map[string]any
	if err := json.Unmarshal(builtinTargets, &doc); err != nil {
		t.Fatalf("targets.json is not JSON: %v", err)
	}
	// breadpkg targets -json prints it in file order, so "all" comes first.
	if strings.Index(string(builtinTargets), `"all"`) > strings.Index(string(builtinTargets), `"nls-ereader-3.0.1"`) {
		t.Error("target order changed")
	}
	// A file passed with -targets means the same as the built-in one when it has the same content.
	path := filepath.Join(t.TempDir(), "copy.json")
	os.WriteFile(path, builtinTargets, 0o644)
	copied, err := LoadTargets(path)
	if err != nil {
		t.Fatal(err)
	}
	builtin, _, _ := ResolveTargets("")
	if strings.Join(copied.TargetOrder, " ") != strings.Join(builtin.TargetOrder, " ") || len(copied.Policies) != len(builtin.Policies) {
		t.Error("a copy of the built-in file should load the same")
	}
	// Mistakes in the file are reported in plain words.
	bad := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(bad, []byte(`{"schema": 1, "targets": {"x": {"descripton": "typo"}}}`), 0o644)
	if _, err := LoadTargets(bad); err == nil || !strings.Contains(err.Error(), `"descripton" is not a field`) {
		t.Errorf("err = %v", err)
	}
}
