package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const version = "0.1.0"

type BuildOptions struct {
	TargetsFile string
	OutDir      string
	NoTest      bool
	Feeds       []string
	Report      func(Summary) // called once per package built
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Record lists every input of a build, written beside the .ipk.
type Record struct {
	Breadpkg string            `json:"breadpkg"`
	Package  string            `json:"package"`
	Version  string            `json:"version"`
	Recipe   string            `json:"recipe_sha256"`
	Targets  string            `json:"targets_sha256"`
	Sources  map[string]string `json:"sources"`
	Scripts  map[string]string `json:"scripts"`
	Files    map[string]string `json:"files"`
	IPK      string            `json:"ipk_sha256"`
}

type unit struct {
	pkg      Package
	pipeline []Step
	prefix   string // maintainer-script file prefix: "" or "NAME."
	ctx      *Ctx
}

// Build runs one recipe and returns the paths of the .ipk files it wrote.
// The recipe directory is the work directory; sources, staging roots and
// scratch files live in a fresh .breadpkg directory inside it.
func Build(dir string, opt BuildOptions) ([]string, error) {
	r, err := LoadRecipe(dir)
	if err != nil {
		return nil, err
	}
	targets, targetsHash, err := loadTargetsFor(r, opt.TargetsFile)
	if err != nil {
		return nil, err
	}
	recipeBytes, _ := os.ReadFile(filepath.Join(r.Dir, "package.yaml"))
	work := filepath.Join(r.Dir, ".breadpkg")
	if err := os.RemoveAll(work); err != nil {
		return nil, err
	}
	srcDir := filepath.Join(work, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		return nil, err
	}
	sources, err := FetchSources(r, srcDir)
	if err != nil {
		return nil, err
	}

	units := []*unit{{pkg: r.Package, pipeline: r.Pipeline}}
	for _, s := range r.Subpackages {
		p := r.Package
		p.Name = s.Name
		p.Description = firstNonEmpty(s.Description, r.Package.Description)
		p.Section = firstNonEmpty(s.Section, r.Package.Section)
		p.Depends, p.RebootRequired, p.Conffiles = s.Depends, false, s.Conffiles
		p.Suggests, p.Provides, p.Replaces, p.Conflicts = nil, nil, nil, nil
		units = append(units, &unit{pkg: p, pipeline: s.Pipeline, prefix: s.Name + "."})
	}
	for _, u := range units {
		u.ctx = &Ctx{Recipe: &Recipe{Package: u.pkg, Dir: r.Dir}, Pkg: u.pkg.Name, WorkDir: r.Dir, SrcDir: srcDir,
			PkgDir: filepath.Join(work, "pkg", u.pkg.Name), Modes: map[string]int64{}, Scripts: map[string]*Parts{},
			Targets: targets}
		if err := os.MkdirAll(u.ctx.PkgDir, 0o755); err != nil {
			return nil, err
		}
		if err := runSteps(u.ctx, u.pipeline); err != nil {
			return nil, fmt.Errorf("%s: %w", u.pkg.Name, err)
		}
		for _, s := range u.pipeline {
			if k := stepKinds[s.Uses]; s.Uses != "" && k.finalize != nil {
				if err := k.finalize(u.ctx, &s.With); err != nil {
					return nil, fmt.Errorf("%s: %w", u.pkg.Name, err)
				}
			}
		}
	}
	if !opt.NoTest {
		if err := runSteps(units[0].ctx, r.Test); err != nil {
			return nil, fmt.Errorf("test: %w", err)
		}
	}

	outDir := opt.OutDir
	if outDir == "" {
		outDir = filepath.Join(r.Dir, "dist")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	var outputs []string
	for _, u := range units {
		ipk, rec, err := assemble(r, u, targets)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", u.pkg.Name, err)
		}
		name := fmt.Sprintf("%s_%s_%s.ipk", u.pkg.Name, u.pkg.Version, u.pkg.Arch)
		out := filepath.Join(outDir, name)
		if err := os.WriteFile(out, ipk, 0o644); err != nil {
			return nil, err
		}
		problems, err := LintFile(out, LintOptions{Feeds: opt.Feeds, Targets: targets})
		if err != nil || len(problems) > 0 {
			os.Remove(out)
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("lint failed for %s:\n  %s", name, strings.Join(problems, "\n  "))
		}
		rec.Breadpkg, rec.Recipe, rec.Targets, rec.Sources, rec.IPK = version, sum(recipeBytes), targetsHash, sources, sum(ipk)
		rb, _ := json.MarshalIndent(rec, "", "  ")
		if err := os.WriteFile(strings.TrimSuffix(out, ".ipk")+".build.json", append(rb, '\n'), 0o644); err != nil {
			return nil, err
		}
		outputs = append(outputs, out)
		if opt.Report != nil {
			opt.Report(newSummary(out, u, ipk, targets))
		}
	}
	return outputs, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func loadTargetsFor(r *Recipe, file string) (*Targets, string, error) {
	t, data, err := ResolveTargets(file)
	if err != nil {
		return nil, "", err
	}
	for _, n := range r.Package.Targets {
		if _, ok := t.Targets[n]; !ok {
			return nil, "", fmt.Errorf("the target %q is not a known target. The targets are: %s", n, strings.Join(sortedKeys(t.Targets), ", "))
		}
	}
	return t, sum(data), nil
}

func runSteps(c *Ctx, steps []Step) error {
	for i, s := range steps {
		if s.Runs != "" {
			if err := runShell(c, s.Runs); err != nil {
				return stepFailure(i+1, s.Runs, err)
			}
			continue
		}
		if apply := stepKinds[s.Uses].apply; apply != nil {
			if err := apply(c, &s.With); err != nil {
				return fmt.Errorf("step %d (%s): %w", i+1, s.Uses, err)
			}
		}
	}
	return nil
}

// runShell runs a script with a cleared environment: only PATH-like system
// variables pass through, plus the build variables.
func runShell(c *Ctx, script string) error {
	cmd := exec.Command("sh", "-e", "-c", script)
	cmd.Dir = c.WorkDir
	env := []string{"srcdir=" + c.SrcDir, "pkgdir=" + c.PkgDir, "workdir=" + c.WorkDir,
		fmt.Sprintf("SOURCE_DATE_EPOCH=%d", sourceDate().Unix()), "TZ=UTC", "LC_ALL=C"}
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "TEMP", "TMP", "SYSTEMROOT", "USERPROFILE"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}

func readUserScript(dir, name string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), err
}

// stripShebang drops a leading #! line so a package's own lines can sit
// inside the generated script.
func stripShebang(b []byte) []byte {
	if bytes.HasPrefix(b, []byte("#!")) {
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			return b[i+1:]
		}
		return nil
	}
	return b
}

func ensureNewline(s string) string {
	if s != "" && !strings.HasSuffix(s, "\n") {
		return s + "\n"
	}
	return s
}

// rebootMarker returns the script block that flags a pending reboot. It touches
// /run/reboot-required, adds the package to /run/reboot-required.pkgs and prints
// a notice. It refuses to write through a symlinked marker.
func rebootMarker(pkg, script string) string {
	verb := "installing"
	if script == "prerm" {
		verb = "removing"
	}
	return fmt.Sprintf(`if [ -L /run/reboot-required ] || [ -L /run/reboot-required.pkgs ]; then
    echo 'Refusing to write a symlinked reboot marker in /run.' >&2
else
    mkdir -p /run
    touch /run/reboot-required
    grep -Fqx '%[1]s' /run/reboot-required.pkgs 2>/dev/null || printf '%%s\n' '%[1]s' >> /run/reboot-required.pkgs
fi
echo 'REBOOT REQUIRED: restart the reader to finish %[2]s %[1]s.'
`, pkg, verb)
}

// checkConffilesStaged checks that each conffile is a regular file in the package.
func checkConffilesStaged(list []string, files []File) error {
	staged := map[string]File{}
	for _, f := range files {
		staged[f.Name] = f
	}
	for _, c := range list {
		f, ok := staged[strings.TrimPrefix(c, "/")]
		if !ok {
			return fmt.Errorf("conffiles: %s is not in the package. Install it with a step, or remove it from conffiles", c)
		}
		if f.Link != "" {
			return fmt.Errorf("conffiles: %s is a symlink. List the file it points to instead", c)
		}
	}
	return nil
}

const header = "#!/bin/sh\nset -eu\n" + skipOffline

// assemble builds one package's control and data archives from its staged tree.
func assemble(r *Recipe, u *unit, t *Targets) ([]byte, *Record, error) {
	p, c := u.pkg, u.ctx
	files, err := c.stagedFiles()
	if err != nil {
		return nil, nil, err
	}
	installed := 0
	for _, f := range files {
		installed += len(f.Data)
	}
	var depends []string
	for _, d := range append(append([]string(nil), p.Depends...), c.Depends...) {
		depends = append(depends, FormatDepend(d))
	}
	var b strings.Builder
	field := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%s: %s\n", k, v)
		}
	}
	field("Package", p.Name)
	field("Version", string(p.Version))
	field("Architecture", p.Arch)
	field("Section", p.Section)
	field("Priority", "optional")
	field("Maintainer", p.Maintainer)
	field("Depends", strings.Join(depends, ", "))
	var suggests []string
	for _, d := range append(append([]string(nil), p.Suggests...), c.Suggests...) {
		suggests = append(suggests, FormatDepend(d))
	}
	field("Suggests", strings.Join(suggests, ", "))
	field("Provides", strings.Join(p.Provides, ", "))
	field("Replaces", strings.Join(p.Replaces, ", "))
	field("Conflicts", formatRelations(p.Conflicts))
	field("Source", p.Source)
	field("License", p.License)
	field("URL", p.URL)
	if p.RebootRequired {
		field("Reboot-Required", "yes")
	}
	field("Bread-Targets", strings.Join(p.Targets, " "))
	field("Bread-Policy", p.Policy)
	field("Description", formatDescription(p.Description))
	field("Installed-Size", fmt.Sprint(installed))
	control := []File{{Name: "control", Mode: 0o644, Data: []byte(b.String())}}
	if len(p.Conffiles) > 0 {
		if err := checkConffilesStaged(p.Conffiles, files); err != nil {
			return nil, nil, err
		}
		control = append(control, File{Name: "conffiles", Mode: 0o644, Data: []byte(strings.Join(p.Conffiles, "\n") + "\n")})
	}

	if err := t.CheckPackage(p.Name, p.Targets, p.Policy, ParseControl(b.String())); err != nil {
		return nil, nil, err
	}
	guard, err := t.Guard(p.Name, p.Targets)
	if err != nil {
		return nil, nil, err
	}
	userPre, err := readUserScript(r.Dir, u.prefix+"preinst")
	if err != nil {
		return nil, nil, err
	}
	if userPre != nil {
		first, _, _ := bytes.Cut(userPre, []byte("\n"))
		if s := strings.TrimSpace(string(first)); s != "#!/bin/sh" && s != "#!/bin/ash" {
			return nil, nil, errors.New("preinst must be a POSIX shell script starting with #!/bin/sh")
		}
	}
	control = append(control, File{Name: "preinst", Mode: 0o755, Data: ChainPreinst(guard, userPre)})

	for _, name := range []string{"postinst", "prerm", "postrm"} {
		user, err := readUserScript(r.Dir, u.prefix+name)
		if err != nil {
			return nil, nil, err
		}
		var frags []string
		if sp := c.Scripts[name]; sp != nil {
			frags = sp.Fragments
		}
		marker := ""
		if p.RebootRequired && (name == "postinst" || name == "prerm") {
			marker = rebootMarker(p.Name, name)
		}
		if user == nil && len(frags) == 0 && marker == "" {
			continue
		}
		own := ensureNewline(string(stripShebang(user)))
		var body string
		switch name {
		case "prerm":
			body = "case \"${1:-}\" in upgrade) exit 0 ;; esac\n" + own
			for i := len(frags) - 1; i >= 0; i-- {
				body += ensureNewline(frags[i])
			}
		default:
			for _, f := range frags {
				body += ensureNewline(f)
			}
			body += own
		}
		body += marker
		control = append(control, File{Name: name, Mode: 0o755, Data: []byte(header + body)})
	}

	rec := &Record{Package: p.Name, Version: string(p.Version), Scripts: map[string]string{}, Files: map[string]string{}}
	for _, f := range control {
		rec.Scripts[f.Name] = sum(f.Data)
	}
	for _, f := range files {
		if f.Link != "" {
			rec.Files[f.Name] = "symlink to " + f.Link
			continue
		}
		rec.Files[f.Name] = sum(f.Data)
	}
	ipk, err := WriteIPK(control, files)
	return ipk, rec, err
}
