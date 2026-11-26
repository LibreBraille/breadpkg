package main

import (
	"bytes"
	"compress/gzip"
	"debug/elf"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type LintOptions struct {
	Feeds   []string // directories or Packages files; enables dependency and version checks
	Targets *Targets // enables the policy checks
}

// LintFile checks one .ipk and returns its problems.
func LintFile(file string, opt LintOptions) ([]string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	ipk, err := ParseIPK(data)
	if err != nil {
		return nil, err
	}
	var problems []string
	add := func(f string, a ...any) { problems = append(problems, fmt.Sprintf(f, a...)) }

	ctl := ipk.controlFile("control")
	if ctl == nil {
		return []string{"control file is missing"}, nil
	}
	fields := ParseControl(string(ctl.Data))
	name, ver, arch := FieldValue(fields, "Package"), FieldValue(fields, "Version"), FieldValue(fields, "Architecture")
	if name == "" || ver == "" {
		add("control needs Package and Version")
	}
	if arch != "armv7-3.2" && arch != "all" {
		add("Architecture is %q; Entware's opkg here installs armv7-3.2 or all", arch)
	}
	if strings.TrimSpace(FieldValue(fields, "License")) == "" {
		add("control has no License")
	}
	for _, s := range []string{"preinst", "postinst", "prerm", "postrm"} {
		if f := ipk.controlFile(s); f != nil {
			if f.Mode&0o111 == 0 {
				add("%s is not executable", s)
			}
			if !bytes.HasPrefix(f.Data, []byte("#!/bin/sh\n")) && !bytes.HasPrefix(f.Data, []byte("#!/bin/ash\n")) {
				add("%s must start with #!/bin/sh", s)
			}
		}
	}

	depends := splitDepends(FieldValue(fields, "Depends"))
	limit := [2]int{2, 26} // firmware glibc
	if hasDepend(depends, "libc") {
		limit = [2]int{2, 27} // Entware glibc
	}
	for _, f := range ipk.Data {
		if strings.HasPrefix(f.Name, "/") || f.Name == ".." || strings.HasPrefix(f.Name, "../") || strings.Contains(f.Name, "/../") {
			add("%s escapes the package root", f.Name)
		}
		if bytes.HasPrefix(f.Data, []byte("\x7fELF")) {
			if arch == "all" {
				add("/%s is an ELF file in an arch all package", f.Name)
				continue
			}
			for _, p := range checkELF(f.Data, limit) {
				add("/%s: %s", f.Name, p)
			}
		}
	}

	// opkg splits Replaces and Provides on commas and spaces, so a version
	// such as "(<< 1.0)" becomes junk names and is ignored.
	if v := FieldValue(fields, "Replaces"); strings.ContainsAny(v, "()<>=") {
		add("Replaces has a version (%s), but opkg ignores versions there and replaces every version", v)
	}
	if v := FieldValue(fields, "Provides"); strings.ContainsAny(v, "()<>=") {
		add("Provides has a version (%s), but opkg ignores versions there and reads the parts as extra package names", v)
	}

	if cf := ipk.controlFile("conffiles"); cf != nil {
		data := map[string]File{}
		for _, f := range ipk.Data {
			data[strings.TrimPrefix(f.Name, "./")] = f
		}
		for _, line := range strings.Split(string(cf.Data), "\n") {
			c := strings.TrimSpace(line)
			if c == "" {
				continue
			}
			f, ok := data[strings.TrimPrefix(c, "/")]
			switch {
			case !strings.HasPrefix(c, "/"):
				add("conffile %s is not an absolute path", c)
			case !ok:
				add("conffile %s is not in the package", c)
			case f.Link != "":
				add("conffile %s is a symlink", c)
			}
		}
	}

	if opt.Targets != nil {
		var names []string
		if v := FieldValue(fields, "Bread-Targets"); v != "" {
			names = strings.Fields(v)
		}
		if err := opt.Targets.CheckPackage(name, names, FieldValue(fields, "Bread-Policy"), fields); err != nil {
			add("%v", err)
		}
	}

	if len(opt.Feeds) > 0 {
		index, err := loadFeeds(opt.Feeds)
		if err != nil {
			return nil, err
		}
		for _, d := range depends {
			dn, op, dv, _ := ParseDepend(d)
			if !index.provides(dn, op, dv) {
				add("dependency %s does not resolve in the feeds", d)
			}
		}
		for _, e := range index.byName[name] {
			if CompareVersions(ver, e.version) <= 0 {
				add("version %s is not higher than the published %s", ver, e.version)
			}
		}
	}
	return problems, nil
}

func splitDepends(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		// "name (>= 1.0)" -> "name >= 1.0"
		part = strings.NewReplacer("(", "", ")", "").Replace(part)
		out = append(out, part)
	}
	return out
}

const (
	emARM       = 40
	efFloatHard = 0x400
	efFloatSoft = 0x200
)

var glibcVersion = regexp.MustCompile(`^GLIBC_(\d+(?:\.\d+)+)$`)

// checkELF returns problems with one ELF file: it must be 32-bit little-endian
// ARM hard-float and use only glibc symbol versions within limit.
func checkELF(data []byte, limit [2]int) []string {
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return []string{"unreadable ELF: " + err.Error()}
	}
	defer f.Close()
	var out []string
	if f.Class != elf.ELFCLASS32 || f.Data != elf.ELFDATA2LSB || f.Machine != elf.EM_ARM {
		return []string{"not a 32-bit little-endian ARM ELF"}
	}
	if f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN {
		out = append(out, "unsupported ELF type; expected an executable or shared object")
	}
	flags := uint32(0)
	if hdr := data[36:40]; len(hdr) == 4 {
		flags = uint32(hdr[0]) | uint32(hdr[1])<<8 | uint32(hdr[2])<<16 | uint32(hdr[3])<<24
	}
	if flags&efFloatHard == 0 || flags&efFloatSoft != 0 {
		out = append(out, "requires the ARM hard-float ABI")
	}
	syms, _ := f.ImportedSymbols()
	seen := map[string]bool{}
	for _, s := range syms {
		if s.Version == "" || seen[s.Version] || !strings.HasPrefix(s.Version, "GLIBC_") {
			continue
		}
		seen[s.Version] = true
		m := glibcVersion.FindStringSubmatch(s.Version)
		if m == nil {
			out = append(out, "unsupported symbol version "+s.Version)
			continue
		}
		parts := strings.Split(m[1], ".")
		major, _ := strconv.Atoi(parts[0])
		minor, _ := strconv.Atoi(parts[1])
		if major > limit[0] || (major == limit[0] && minor > limit[1]) {
			out = append(out, fmt.Sprintf("requires %s, newer than glibc %d.%d", s.Version, limit[0], limit[1]))
		}
	}
	return out
}

// ---- feed index -------------------------------------------------------

type feedEntry struct {
	version  string
	provides []string
}

type feedIndex struct{ byName map[string][]feedEntry }

func (f *feedIndex) provides(name, op, version string) bool {
	for _, e := range f.byName[name] {
		if op == "" || satisfies(e.version, op, version) {
			return true
		}
	}
	// A virtual name, like bread-speech-runtime, has no version of its own.
	// opkg compares a versioned dependency on it with the provider's version.
	for _, entries := range f.byName {
		for _, e := range entries {
			for _, p := range e.provides {
				if p == name && (op == "" || satisfies(e.version, op, version)) {
					return true
				}
			}
		}
	}
	return false
}

func satisfies(have, op, want string) bool {
	c := CompareVersions(have, want)
	switch op {
	case "<<":
		return c < 0
	case "<=":
		return c <= 0
	case "=":
		return c == 0
	case ">=":
		return c >= 0
	case ">>":
		return c > 0
	}
	return false
}

func loadFeeds(paths []string) (*feedIndex, error) {
	idx := &feedIndex{byName: map[string][]feedEntry{}}
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			p = filepath.Join(p, "Packages")
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("feed %s: %w", p, err)
		}
		if bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
			zr, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				return nil, err
			}
			if data, err = io.ReadAll(zr); err != nil {
				return nil, err
			}
		}
		for _, stanza := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n\n") {
			fields := ParseControl(stanza)
			name := FieldValue(fields, "Package")
			if name == "" {
				continue
			}
			e := feedEntry{version: FieldValue(fields, "Version")}
			for _, pr := range strings.Split(FieldValue(fields, "Provides"), ",") {
				if pr = strings.TrimSpace(pr); pr != "" {
					e.provides = append(e.provides, strings.Fields(pr)[0])
				}
			}
			idx.byName[name] = append(idx.byName[name], e)
		}
	}
	return idx, nil
}
