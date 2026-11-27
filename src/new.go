package main

import (
	"bufio"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// NewOptions controls breadpkg new.
type NewOptions struct {
	Dir         string   // directory to create, or to set up if it already has files; "" is the current directory
	Type        string   // script, app, boot-hook or speech-engine; "" asks, or means script
	URL         string   // a source tarball to build from
	Interactive bool     // ask questions
	Targets     *Targets // lets the user pick readers and a policy
}

// ---- asking questions ---------------------------------------------------

type prompter struct {
	in          *bufio.Reader
	out         io.Writer
	interactive bool
}

func (p *prompter) line() (string, bool) {
	s, err := p.in.ReadString('\n')
	if err != nil && s == "" {
		return "", false
	}
	return strings.TrimSpace(s), true
}

// ask returns the answer, or def when the user just presses Enter.
func (p *prompter) ask(question, def string) string {
	if !p.interactive {
		return def
	}
	if def != "" {
		fmt.Fprintf(p.out, "%s [%s]: ", question, def)
	} else {
		fmt.Fprintf(p.out, "%s: ", question)
	}
	if s, ok := p.line(); ok && s != "" {
		return s
	}
	return def
}

func (p *prompter) confirm(question string, def bool) bool {
	if !p.interactive {
		return def
	}
	hint := "[Y/n]"
	if !def {
		hint = "[y/N]"
	}
	fmt.Fprintf(p.out, "%s %s: ", question, hint)
	s, ok := p.line()
	if !ok || s == "" {
		return def
	}
	return strings.HasPrefix(strings.ToLower(s), "y")
}

// choose shows a numbered list and returns the 0-based pick.
func (p *prompter) choose(question string, options []string, def int) int {
	if !p.interactive {
		return def
	}
	fmt.Fprintln(p.out, question)
	for i, o := range options {
		fmt.Fprintf(p.out, "  %d) %s\n", i+1, o)
	}
	for {
		fmt.Fprintf(p.out, "Choose 1-%d [%d]: ", len(options), def+1)
		s, ok := p.line()
		if !ok || s == "" {
			return def
		}
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= len(options) {
			return n - 1
		}
		fmt.Fprintln(p.out, "Please type one of the numbers.")
	}
}

// pickMany lets the user choose several; Enter keeps the defaults.
func (p *prompter) pickMany(question string, options []string, defaults []int) []int {
	if !p.interactive {
		return defaults
	}
	fmt.Fprintln(p.out, question)
	isDefault := map[int]bool{}
	for _, d := range defaults {
		isDefault[d] = true
	}
	for i, o := range options {
		mark := " "
		if isDefault[i] {
			mark = "*"
		}
		fmt.Fprintf(p.out, " %s%d) %s\n", mark, i+1, o)
	}
	for {
		fmt.Fprint(p.out, "Numbers separated by commas, or Enter for the starred ones: ")
		s, ok := p.line()
		if !ok || s == "" {
			return defaults
		}
		var picks []int
		valid := true
		for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
			n, err := strconv.Atoi(part)
			if err != nil || n < 1 || n > len(options) {
				valid = false
				break
			}
			picks = append(picks, n-1)
		}
		if valid && len(picks) > 0 {
			sort.Ints(picks)
			return picks
		}
		fmt.Fprintln(p.out, "Please type numbers from the list.")
	}
}

// ---- defaults -----------------------------------------------------------

var badNameChars = regexp.MustCompile(`[^a-z0-9+_.-]+`)

func suggestName(s string) string {
	s = strings.Trim(badNameChars.ReplaceAllString(strings.ToLower(s), "-"), "-.")
	if s == "" {
		return "my-package"
	}
	return s
}

func gitIdentity() string {
	get := func(key string) string {
		out, err := exec.Command("git", "config", key).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	name, email := get("user.name"), get("user.email")
	switch {
	case name != "" && email != "":
		return name + " <" + email + ">"
	case name != "":
		return name
	}
	return "Your Name <you@example.com>"
}

var tarballName = regexp.MustCompile(`^(.+?)[-_]v?(\d[A-Za-z0-9.+~_]*)\.(?:tar\.gz|tgz)$`)

// yamlText quotes a string for YAML when it needs it.
// yamlText writes s as a YAML scalar, bare when that reads back as the same
// string. Values such as null, true or 2048 would read back as something else,
// so they are quoted.
func yamlText(s string) string {
	if regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._/+()<>@,-]*$`).MatchString(s) && !strings.Contains(s, "  ") {
		var back any
		if yaml.Unmarshal([]byte(s), &back) == nil && back == s {
			return s
		}
	}
	return strconv.Quote(s)
}

func snake(s string) string {
	return regexp.MustCompile(`[^A-Za-z0-9]+`).ReplaceAllString(s, "_")
}

// ---- the plan -----------------------------------------------------------

// A stub is a file that new writes beside the recipe.
type stub struct {
	name string
	text string
	mode os.FileMode
}

type plan struct {
	name, version, description, maintainer, license string
	arch, abi                                       string
	depends                                         []string
	policy                                          string
	targets                                         []string
	source                                          *Source
	comments                                        []string // lines above the pipeline
	steps                                           []string // YAML lines for the pipeline
	stubs                                           []stub
}

func (pl *plan) yaml() string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("package:")
	w("  name: %s", pl.name)
	w("  version: %q", pl.version)
	w("  arch: %s", pl.arch)
	if pl.abi != "" {
		w("  abi: %s", pl.abi)
	}
	w("  description: %s", yamlText(pl.description))
	w("  maintainer: %s", yamlText(pl.maintainer))
	w("  license: %s", yamlText(pl.license))
	if len(pl.depends) > 0 {
		w("  depends:")
		for _, d := range pl.depends {
			w("    - %s", d)
		}
	}
	if pl.policy != "" {
		w("  policy: %s", pl.policy)
	}
	w("  targets: [%s]", strings.Join(pl.targets, ", "))
	if pl.source != nil {
		w("")
		w("sources:")
		w("  - url: %s", pl.source.URL)
		w("    sha256: %q", string(pl.source.SHA256))
	}
	w("")
	w("pipeline:")
	for _, c := range pl.comments {
		w("  # %s", c)
	}
	for _, s := range pl.steps {
		w("%s", s)
	}
	return b.String()
}

func installStep(from, to, mode string) string {
	if mode == "" {
		return fmt.Sprintf("  - uses: install\n    with: {from: %s, to: %s}", from, to)
	}
	return fmt.Sprintf("  - uses: install\n    with: {from: %s, to: %s, mode: %q}", from, to, mode)
}

// ---- the command --------------------------------------------------------

// New creates a package recipe. In a directory that already has files it looks
// for programs, scripts and so on and offers to package what it finds.
func New(opts NewOptions, in io.Reader, out io.Writer) error {
	pr := &prompter{in: bufio.NewReader(in), out: out, interactive: opts.Interactive}
	dir := opts.Dir
	if dir == "" {
		dir = "."
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "package.yaml")); err == nil {
		return fmt.Errorf("%s already has a package.yaml. Run breadpkg build to build it, or edit it", dir)
	}
	_, statErr := os.Stat(dir)
	existed := statErr == nil

	pl := &plan{version: "0.1-1", maintainer: gitIdentity(), license: "MIT"}
	name := suggestName(filepath.Base(dir))

	var found *Detection
	if existed {
		if d, err := Detect(dir); err == nil && !d.Empty() {
			found = d
			fmt.Fprintln(out, d.describe())
			if !pr.confirm("Package what I found?", true) {
				found = nil
			}
		}
	}
	if !existed || found == nil {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}

	kind := opts.Type
	if found == nil && kind == "" {
		kinds := []string{
			"A script or small program (installs in /opt/bin)",
			"An app with a menu entry",
			"A boot hook (runs when the reader starts)",
			"A speech engine",
		}
		kind = []string{"script", "app", "boot-hook", "speech-engine"}[pr.choose("What are you packaging?", kinds, 0)]
	}

	// A tarball gives a name, a version and a hash.
	if opts.URL != "" {
		if err := pl.fromURL(opts.URL, &name, out); err != nil {
			return err
		}
	}
	pl.name = suggestName(pr.ask("Package name", name))
	pl.version = pr.ask("Version", pl.version)
	if pl.description == "" {
		pl.description = "One line about " + pl.name + "."
	}
	pl.description = pr.ask("One-line description", pl.description)
	pl.maintainer = pr.ask("Maintainer", pl.maintainer)
	if found != nil && found.License != "" {
		pl.license = found.License
		fmt.Fprintf(out, "License: %s (from %s)\n", found.License, found.LicenseFile)
	} else {
		pl.license = pr.ask("License (an SPDX name like MIT or GPL-3.0)", pl.license)
	}

	if found != nil {
		pl.fromDetection(found)
	} else if err := pl.fromTemplate(kind, pr); err != nil {
		return err
	}

	if err := pl.chooseReaders(opts.Targets, pr, out); err != nil {
		return err
	}
	return pl.write(dir, existed, out)
}

func (pl *plan) fromURL(rawURL string, name *string, out io.Writer) error {
	data, err := download(rawURL, "")
	if err != nil {
		return fmt.Errorf("could not download %s: %w", rawURL, err)
	}
	pl.source = &Source{URL: rawURL, SHA256: QuotedString(sum(data))}
	if u, err := url.Parse(rawURL); err == nil {
		if m := tarballName.FindStringSubmatch(path.Base(u.Path)); m != nil {
			*name = suggestName(m[1])
			pl.version = m[2] + "-1"
		}
	}
	fmt.Fprintf(out, "Downloaded %s\n  sha256 %s\n", rawURL, sum(data))
	pl.comments = append(pl.comments, "The source is unpacked in $srcdir. Build it here, then install what it makes, for example:",
		"- runs: make -C $srcdir/NAME")
	return nil
}

func (pl *plan) fromDetection(d *Detection) {
	pl.arch = "all"
	if d.HasARM {
		pl.arch = "armv7-3.2"
	}
	pl.abi = d.ABI
	if pl.abi == "" && pl.arch == "armv7-3.2" {
		pl.abi = "firmware"
	}
	switch pl.abi {
	case "entware":
		pl.depends = append(pl.depends, "libc")
	}
	if d.Build != "" {
		pl.steps = append(pl.steps, "  - runs: "+d.Build)
	}
	for _, t := range d.Trees {
		pl.steps = append(pl.steps, installStep(t.Path, "/"+t.Path, ""))
	}
	for _, f := range d.Programs {
		pl.steps = append(pl.steps, installStep(f.Path, d.installPath(pl.name, f, "program"), "0755"))
	}
	for _, f := range d.Libraries {
		pl.steps = append(pl.steps, installStep(f.Path, d.installPath(pl.name, f, "library"), "0755"))
	}
	for _, f := range d.Scripts {
		pl.steps = append(pl.steps, installStep(f.Path, d.installPath(pl.name, f, "script"), "0755"))
	}
	for _, f := range d.BootHooks {
		pl.steps = append(pl.steps, installStep(f.Path, d.installPath(pl.name, f, "bootHook"), "0755"))
	}
	if m := d.Menu; m != nil {
		pl.depends = append(pl.depends, "bread-app-runtime >= 0.3-4")
		name := m.Name
		if name == "" {
			name = pl.name
		}
		entry := ""
		if !m.Entry {
			entry = "\n      entry: false"
		}
		id := ""
		if m.ID != 0 {
			id = fmt.Sprintf("\n      id: %d", m.ID)
		}
		opens := ""
		if len(m.Extensions) > 0 {
			quoted := make([]string, len(m.Extensions))
			for i, e := range m.Extensions {
				quoted[i] = yamlText(e)
			}
			opens = "\n      extensions: [" + strings.Join(quoted, ", ") + "]"
		}
		if m.ExtensionsMode != "" {
			opens += "\n      extensions_mode: " + yamlText(m.ExtensionsMode)
		}
		pl.steps = append(pl.steps, fmt.Sprintf("  - uses: menu\n    with:\n      app_id: %s%s\n      name: %s\n      exec: %s\n      service: %s%s%s",
			yamlText(m.AppID), id, yamlText(name), yamlText(m.Exec), yamlText(m.Service), opens, entry))
		pl.comments = append(pl.comments, "The menu step replaces "+m.Path+": breadpkg writes the registry file itself.")
	}
	for _, w := range d.Warnings {
		pl.comments = append(pl.comments, "Check: "+w)
	}
}

func (pl *plan) fromTemplate(kind string, pr *prompter) error {
	name := pl.name
	switch kind {
	case "script":
		pl.arch = "all"
		pl.stubs = append(pl.stubs, stub{name, "#!/bin/sh\necho \"Hello from " + name + "\"\n", 0o755})
		pl.steps = append(pl.steps, installStep(name, "/opt/bin/"+name, "0755"))
	case "app":
		pl.arch, pl.abi = "armv7-3.2", "firmware"
		pl.depends = []string{"bread-app-runtime >= 0.3-4"}
		label := titleWords(strings.NewReplacer("-", " ", "_", " ").Replace(name))
		label = pr.ask("Name shown in the menu", label)
		appID := pr.ask("App ID, a reverse-DNS name of your own", "org.example."+strings.ReplaceAll(name, "_", "-"))
		if strings.HasPrefix(appID, "org.example.") {
			appID += "  # TODO: use a reverse-DNS name of your own"
		}
		service := pr.ask("D-Bus service name", snake(name))
		entry := pr.confirm("Show it in the reader's menu?", true)
		atBoot := entry && pr.confirm("Start it when the reader boots? (No: when it is first chosen in the menu)", true)
		pl.comments = append(pl.comments, "TODO: build your program, then install it. A build step goes here, for example:", "- runs: sh build.sh")
		pl.steps = append(pl.steps, installStep("dist/"+name, "/opt/lib/"+name+"/"+name, "0755"))
		menu := fmt.Sprintf("  - uses: menu\n    with:\n      app_id: %s\n      name: %s\n      exec: /opt/bin/bread-app-run /opt/lib/%s/%s --daemon\n      service: %s",
			appID, yamlText(label), name, name, service)
		if !entry {
			menu += "\n      entry: false"
		}
		pl.steps = append(pl.steps, menu)
		if atBoot {
			pl.steps = append(pl.steps, "  - uses: boot")
		} else {
			pl.steps = append(pl.steps, "  - uses: boot\n    with:\n      start: menu")
		}
	case "boot-hook":
		pl.arch = "all"
		order := pr.ask("Start order, 00 to 99 (higher starts later)", "80")
		hook := "S" + order + name
		pl.stubs = append(pl.stubs, stub{hook, "#!/bin/sh\ncase \"${1:-start}\" in\n    start) echo \"starting " + name + "\" ;;\n    stop) : ;;\n    restart) \"$0\" stop; \"$0\" start ;;\n    *) echo \"Usage: " + hook + " {start|stop|restart}\" >&2; exit 2 ;;\nesac\n", 0o755})
		pl.steps = append(pl.steps, installStep(hook, "/opt/etc/init.d/"+hook, "0755"))
	case "speech-engine":
		pl.arch, pl.abi = "armv7-3.2", "entware"
		pl.depends = []string{"libc"}
		id := pr.ask("Engine ID", strings.TrimPrefix(name, "tts-"))
		pl.stubs = append(pl.stubs,
			stub{"provider", "#!/bin/sh\n# TODO: replace this with the engine's program.\necho \"" + name + "\"\n", 0o755},
			stub{id + ".conf", "name=" + titleWords(id) + "\n", 0o644})
		pl.steps = append(pl.steps,
			installStep("provider", "/opt/lib/"+name+"/provider", "0755"),
			installStep(id+".conf", "/opt/share/nls-speech/synthesizers/"+id+".conf", ""),
			fmt.Sprintf("  - uses: speech-provider\n    with: {id: %s, name: %s}", id, yamlText(titleWords(id))),
			"  - uses: checksums\n    with: {paths: absolute}")
	default:
		return fmt.Errorf("unknown package type %q. Choose script, app, boot-hook or speech-engine", kind)
	}
	return nil
}

// chooseReaders fills in the policy and targets.
func (pl *plan) chooseReaders(t *Targets, pr *prompter, out io.Writer) error {
	if t == nil {
		pl.targets = []string{"braille-reader-2.6.0", "nls-ereader-3.0.1", "nls-ereader-3.1.0"}
		fmt.Fprintln(out, "I did not find a targets list, so I listed the usual firmware targets. Pass -targets to choose from the real list.")
		return nil
	}
	var names []string
	for _, n := range sortedKeys(t.Policies) {
		for tn, tg := range t.Targets {
			if tn != "all" && t.Policies[n].within(tg) == "" {
				names = append(names, n)
				break
			}
		}
	}
	if len(names) > 0 {
		options := []string{"Any reader"}
		for _, n := range names {
			desc := t.Policies[n].Description
			if desc == "" {
				desc = n
			}
			options = append(options, fmt.Sprintf("%s (policy %s)", desc, n))
		}
		if pick := pr.choose("Which readers is it for?", options, 0); pick > 0 {
			pl.policy = names[pick-1]
		}
	}
	var candidates, labels []string
	order := t.TargetOrder
	if len(order) == 0 {
		order = sortedKeys(t.Targets)
	}
	for _, n := range order {
		tg := t.Targets[n]
		if n == "all" {
			continue
		}
		if pl.policy != "" && t.Policies[pl.policy].within(tg) != "" {
			continue
		}
		candidates = append(candidates, n)
		labels = append(labels, fmt.Sprintf("%s: %s", n, tg.Description))
	}
	if len(candidates) == 0 {
		return fmt.Errorf("no target fits the policy %s. Add a target for those readers first", pl.policy)
	}
	var defaults []int
	for i := range candidates {
		defaults = append(defaults, i)
	}
	for _, i := range pr.pickMany("Which firmware does it support?", labels, defaults) {
		pl.targets = append(pl.targets, candidates[i])
	}
	return nil
}

func (pl *plan) write(dir string, existed bool, out io.Writer) error {
	created := []string{}
	put := func(name, text string, mode os.FileMode, overwrite bool) error {
		file := filepath.Join(dir, name)
		if _, err := os.Stat(file); err == nil && !overwrite {
			return nil
		}
		if err := os.WriteFile(file, []byte(text), mode); err != nil {
			return err
		}
		created = append(created, name)
		return nil
	}
	if err := put("package.yaml", pl.yaml(), 0o644, true); err != nil {
		return err
	}
	for _, s := range pl.stubs {
		if err := put(s.name, s.text, s.mode, false); err != nil {
			return err
		}
	}
	if err := put(".gitignore", "dist/\n.breadpkg/\n", 0o644, false); err != nil {
		return err
	}
	rel := dir
	if cwd, err := os.Getwd(); err == nil {
		if r, err := filepath.Rel(cwd, dir); err == nil {
			rel = r
		}
	}
	fmt.Fprintf(out, "\nCreated %s\n", strings.Join(created, ", "))
	fmt.Fprintf(out, "in %s\n", rel)
	if strings.Contains(pl.yaml(), "TODO") {
		fmt.Fprintln(out, "Open package.yaml and finish the lines marked TODO.")
	}
	next := "breadpkg build"
	if rel != "." {
		next += " " + rel
	}
	fmt.Fprintf(out, "Then build it with: %s\n", next)
	return nil
}

// ---- describing what was found ------------------------------------------

func (d *Detection) describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Found in %s:\n", d.Dir)
	row := func(kind, file, note string) { fmt.Fprintf(&b, "  %-10s %-24s %s\n", kind, file, note) }
	for _, f := range d.Trees {
		row("tree", f.Path+"/", f.Note)
	}
	for _, f := range d.Programs {
		row("program", f.Path, f.Note)
	}
	for _, f := range d.Libraries {
		row("library", f.Path, f.Note)
	}
	for _, f := range d.BootHooks {
		row("boot hook", f.Path, f.Note)
	}
	for _, f := range d.Scripts {
		row("script", f.Path, f.Note)
	}
	if m := d.Menu; m != nil {
		note := "the reader picks its activity number"
		if m.ID != 0 {
			note = fmt.Sprintf("registers activity %d", m.ID)
		}
		if !m.Entry {
			note += ", no menu entry"
		}
		row("menu", m.Path, note)
	}
	if d.LicenseFile != "" {
		note := d.License
		if note == "" {
			note = "license not recognised"
		}
		row("license", d.LicenseFile, note)
	}
	if d.Build != "" {
		row("build", d.BuildFile, "will run: "+d.Build)
	}
	for _, f := range d.Skipped {
		row("skipped", f.Path, f.Note)
	}
	for _, w := range d.Warnings {
		fmt.Fprintf(&b, "  warning: %s\n", w)
	}
	return strings.TrimRight(b.String(), "\n")
}
