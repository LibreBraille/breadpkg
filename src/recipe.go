package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// QuotedString is a YAML scalar that must be written with quotes, so values
// such as 1.10 or an all-digit hash are never read as numbers.
type QuotedString string

func (q *QuotedString) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode || n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) == 0 {
		return fmt.Errorf("line %d: this value must be quoted, for example version: \"1.0-1\"", n.Line)
	}
	*q = QuotedString(n.Value)
	return nil
}

type Recipe struct {
	Package     Package      `yaml:"package"`
	Sources     []Source     `yaml:"sources"`
	Pipeline    []Step       `yaml:"pipeline"`
	Test        []Step       `yaml:"test"`
	Subpackages []Subpackage `yaml:"subpackages"`

	Dir string `yaml:"-"`
}

type Package struct {
	Name           string       `yaml:"name"`
	Version        QuotedString `yaml:"version"`
	Arch           string       `yaml:"arch"`
	ABI            string       `yaml:"abi"`
	Description    string       `yaml:"description"`
	Section        string       `yaml:"section"`
	Maintainer     string       `yaml:"maintainer"`
	License        string       `yaml:"license"`
	URL            string       `yaml:"url"`
	RebootRequired bool         `yaml:"reboot-required"`
	Conffiles      []string     `yaml:"conffiles"`
	Depends        []string     `yaml:"depends"`
	Suggests       []string     `yaml:"suggests"`
	Provides       []string     `yaml:"provides"`
	Replaces       []string     `yaml:"replaces"`
	Conflicts      []string     `yaml:"conflicts"`
	Source         string       `yaml:"source"`
	Targets        []string     `yaml:"targets"`
	Policy         string       `yaml:"policy"`
}

type Source struct {
	URL    string       `yaml:"url"`
	SHA256 QuotedString `yaml:"sha256"`
	Strip  int          `yaml:"strip"`
	Dir    string       `yaml:"dir"`
}

type Step struct {
	Runs string    `yaml:"runs"`
	Uses string    `yaml:"uses"`
	With yaml.Node `yaml:"with"`
}

type Subpackage struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Section     string   `yaml:"section"`
	Depends     []string `yaml:"depends"`
	Conffiles   []string `yaml:"conffiles"`
	Pipeline    []Step   `yaml:"pipeline"`
}

var (
	namePattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9+_.-]*$`)
	versionPattern   = regexp.MustCompile(`^[0-9][A-Za-z0-9.+~_]*(-[A-Za-z0-9.+~_]+)?$`)
	sourceURLPattern = regexp.MustCompile(`^https://[A-Za-z0-9.-]+/[^\s\x00-\x1f]+$`)
	dependPattern    = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9+_.-]*)(?:\s*(<<|<=|=|>=|>>)\s*(\S+))?$`)
)

func decodeStrict(data []byte, out any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil {
		return err
	}
	return nil
}

func LoadRecipe(dir string) (*Recipe, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "package.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("there is no package.yaml in %s. Run breadpkg new to create one", dir)
	}
	if err != nil {
		return nil, err
	}
	var r Recipe
	if err := decodeStrict(data, &r); err != nil {
		return nil, fmt.Errorf("package.yaml has a problem:\n%w", friendlyYAML(err, true))
	}
	r.Dir = dir
	if err := r.Validate(); err != nil {
		return nil, fmt.Errorf("package.yaml: %w", err)
	}
	return &r, nil
}

func (r *Recipe) Validate() error {
	p := &r.Package
	if !namePattern.MatchString(p.Name) {
		return fmt.Errorf("the package name %q is not valid. Use lowercase letters, digits and + _ . - , starting with a letter or digit", p.Name)
	}
	if !versionPattern.MatchString(string(p.Version)) {
		return fmt.Errorf("the version %q is not valid. Use something like \"1.0-1\": the version, a dash, then a release number", p.Version)
	}
	switch p.Arch {
	case "armv7-3.2", "all":
	default:
		return fmt.Errorf("arch must be armv7-3.2 (for programs) or all (for scripts and data), not %q", p.Arch)
	}
	switch p.ABI {
	case "", "none", "firmware", "entware":
	default:
		return fmt.Errorf("abi must be firmware, entware or none, not %q", p.ABI)
	}
	if p.Arch == "all" && p.ABI != "" && p.ABI != "none" {
		return errors.New("arch all is for packages with no programs, so it cannot have an abi. Remove abi, or use arch armv7-3.2")
	}
	for _, f := range []struct{ name, value string }{
		{"description", p.Description}, {"license", p.License}, {"maintainer", p.Maintainer}} {
		if strings.TrimSpace(f.value) == "" {
			return fmt.Errorf("%s is required: add a line like %s: ... under package", f.name, f.name)
		}
	}
	if len(p.Targets) == 0 {
		return errors.New("targets is required: list the firmware this package supports, for example targets: [braille-reader-2.6.0]")
	}
	if err := checkDepends(p.Depends); err != nil {
		return err
	}
	switch p.ABI {
	case "entware":
		if !hasDepend(p.Depends, "libc") {
			return errors.New("abi entware means the program uses Entware's libraries, so add libc to depends")
		}
	case "firmware":
		if hasDepend(p.Depends, "libc") {
			return errors.New("abi firmware means the program uses the reader's own libraries, so remove libc from depends (or use abi entware)")
		}
	}
	if err := checkDepends(p.Suggests); err != nil {
		return err
	}
	for _, v := range p.Provides {
		if !namePattern.MatchString(v) || v == p.Name {
			return fmt.Errorf("provides: %q is not a valid package name, or names this package itself", v)
		}
	}
	// opkg reads Replaces as bare names: a version there is split into junk
	// names and ignored, so the package would replace every version.
	for _, v := range p.Replaces {
		name, op, _, err := ParseDepend(v)
		if err == nil && op != "" {
			return fmt.Errorf("replaces: %q has a version, but opkg ignores versions in Replaces and would replace every version of %s. List the name alone", v, name)
		}
		if err != nil || !namePattern.MatchString(name) || name == p.Name {
			return fmt.Errorf("replaces: %q is not a valid package name, or names this package itself", v)
		}
	}
	// conflicts may carry a version, like depends: "nls-speech <= 0.5-2".
	for _, v := range p.Conflicts {
		name, _, _, err := ParseDepend(v)
		if err != nil || !namePattern.MatchString(name) || name == p.Name {
			return fmt.Errorf("conflicts: %q is not a valid package name or version constraint, or names this package itself", v)
		}
	}
	if err := checkConffiles(p.Conffiles); err != nil {
		return err
	}
	if p.Source != "" && !sourceURLPattern.MatchString(p.Source) {
		return fmt.Errorf("source must be an https:// URL with no spaces, not %q", p.Source)
	}
	for i, s := range r.Sources {
		if s.URL == "" {
			return fmt.Errorf("source %d needs a url", i+1)
		}
		if s.Strip < 0 {
			return fmt.Errorf("source %d: strip cannot be negative", i+1)
		}
		if s.Dir != "" && (path.IsAbs(s.Dir) || path.Clean(s.Dir) != s.Dir || s.Dir == "." || strings.HasPrefix(s.Dir, "../") || s.Dir == "..") {
			return fmt.Errorf("source %d: dir must be a plain relative path such as svox-pico", i+1)
		}
	}
	for _, steps := range [][]Step{r.Pipeline, r.Test} {
		if err := checkSteps(steps); err != nil {
			return err
		}
	}
	seen := map[string]bool{p.Name: true}
	for _, s := range r.Subpackages {
		if !namePattern.MatchString(s.Name) || seen[s.Name] {
			return fmt.Errorf("the subpackage name %q is not valid or is used twice", s.Name)
		}
		seen[s.Name] = true
		if err := checkDepends(s.Depends); err != nil {
			return err
		}
		if err := checkConffiles(s.Conffiles); err != nil {
			return fmt.Errorf("subpackage %s: %w", s.Name, err)
		}
		if err := checkSteps(s.Pipeline); err != nil {
			return err
		}
	}
	return nil
}

// checkConffiles checks that each conffile is a clean absolute path, listed once.
func checkConffiles(list []string) error {
	seen := map[string]bool{}
	for _, c := range list {
		if !path.IsAbs(c) || path.Clean(c) != c || c == "/" || strings.ContainsAny(c, " \t\n") {
			return fmt.Errorf("conffiles: %q must be an absolute path on the reader with no spaces, such as /opt/etc/hello.conf", c)
		}
		if seen[c] {
			return fmt.Errorf("conffiles: %s is listed twice", c)
		}
		seen[c] = true
	}
	return nil
}

func stepNames() []string {
	names := make([]string, 0, len(stepKinds))
	for n := range stepKinds {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func checkSteps(steps []Step) error {
	for i, s := range steps {
		if (s.Runs == "") == (s.Uses == "") {
			return fmt.Errorf("step %d must have either runs: or uses:, and not both", i+1)
		}
		if s.Runs != "" && s.With.Kind != 0 {
			return fmt.Errorf("step %d: runs takes a command, not a with block", i+1)
		}
		if s.Uses != "" {
			if _, ok := stepKinds[s.Uses]; !ok {
				return fmt.Errorf("step %d: there is no step called %q. The steps are: %s", i+1, s.Uses, strings.Join(stepNames(), ", "))
			}
		}
	}
	return nil
}

// ParseDepend splits "name >= 1.0-2" into its parts.
func ParseDepend(d string) (name, op, version string, err error) {
	m := dependPattern.FindStringSubmatch(strings.TrimSpace(d))
	if m == nil {
		return "", "", "", fmt.Errorf("the dependency %q is not valid. Write a package name, or a name with a version like \"bread-app-runtime >= 0.2-3\"", d)
	}
	return m[1], m[2], m[3], nil
}

func checkDepends(list []string) error {
	for _, d := range list {
		if _, _, _, err := ParseDepend(d); err != nil {
			return err
		}
	}
	return nil
}

func hasDepend(list []string, name string) bool {
	for _, d := range list {
		if n, _, _, err := ParseDepend(d); err == nil && n == name {
			return true
		}
	}
	return false
}

// formatRelations renders a list of relations as one control-field value.
func formatRelations(list []string) string {
	out := make([]string, len(list))
	for i, d := range list {
		out[i] = FormatDepend(d)
	}
	return strings.Join(out, ", ")
}

// FormatDepend renders a dependency the way opkg reads it: name (>= ver).
func FormatDepend(d string) string {
	name, op, version, _ := ParseDepend(d)
	if op == "" {
		return name
	}
	return fmt.Sprintf("%s (%s %s)", name, op, version)
}
