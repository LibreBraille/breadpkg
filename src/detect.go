package main

import (
	"bytes"
	"debug/elf"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Found is one thing breadpkg noticed in a directory.
type Found struct {
	Path string // relative to the directory, with slashes
	Note string
}

// DetectedMenu is a menu registry file found in the directory.
type DetectedMenu struct {
	Path    string
	AppID   string
	ID      int // 0 when the registry file leaves it to the reader
	Name    string
	Exec    string
	Service string
	Entry   bool
	// Extensions and ExtensionsMode are the file types it opens, as the file lists them.
	Extensions     []string
	ExtensionsMode string
}

// Detection is what Detect learned about a directory that already has files.
type Detection struct {
	Dir         string
	Trees       []Found // top-level directories laid out like the reader: opt, etc, usr
	Programs    []Found // ARM programs
	Libraries   []Found // ARM shared libraries
	Scripts     []Found // shell scripts to install in /opt/bin
	BootHooks   []Found // scripts named S00name, for the init directory
	Menu        *DetectedMenu
	License     string // an SPDX identifier
	LicenseFile string
	Build       string // a command that probably builds the program
	BuildFile   string
	ABI         string // firmware or entware, from the programs found
	HasARM      bool   // some file is an ARM program or library
	Skipped     []Found
	Warnings    []string
}

// Empty reports whether there is nothing to package.
func (d *Detection) Empty() bool {
	return len(d.Trees)+len(d.Programs)+len(d.Libraries)+len(d.Scripts)+len(d.BootHooks) == 0 && d.Menu == nil
}

var (
	bootHookName = regexp.MustCompile(`^S\d\d.+`)
	skipDirs     = map[string]bool{".git": true, ".breadpkg": true, "dist": true, "vendor": true, "node_modules": true, "testdata": true}
	notPackaged  = map[string]bool{"build.sh": true, "configure": true, "package.yaml": true, "preinst": true, "postinst": true, "prerm": true, "postrm": true}
	licenseNames = map[string]bool{"LICENSE": true, "LICENSE.txt": true, "LICENSE.md": true, "COPYING": true, "COPYING.txt": true}
	licenseSigns = []struct{ needle, id string }{
		{"permission is hereby granted, free of charge", "MIT"},
		{"apache license", "Apache-2.0"},
		{"gnu lesser general public license", "LGPL-2.1"},
		{"gnu affero general public license", "AGPL-3.0"},
		{"mozilla public license", "MPL-2.0"},
		{"redistribution and use in source and binary forms", "BSD-3-Clause"},
		{"permission to use, copy, modify, and/or distribute", "ISC"},
	}
)

// Detect looks through dir for things that can be packaged: programs, scripts,
// boot hooks, a menu registry file, or a tree already laid out like the reader.
func Detect(dir string) (*Detection, error) {
	d := &Detection{Dir: dir}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		switch {
		case e.IsDir() && (name == "opt" || name == "etc" || name == "usr"):
			count := 0
			filepath.WalkDir(filepath.Join(dir, name), func(p string, de fs.DirEntry, err error) error {
				if err == nil && !de.IsDir() {
					count++
					d.inspectELF(dir, p)
				}
				return nil
			})
			if count > 0 {
				d.Trees = append(d.Trees, Found{name, plural(count, "file") + ", installed to /" + name})
			}
		case !e.IsDir() && licenseNames[name]:
			d.LicenseFile = name
			d.License = sniffLicense(filepath.Join(dir, name))
		case !e.IsDir() && name == "build.sh":
			d.Build, d.BuildFile = "sh build.sh", name
		case !e.IsDir() && (name == "Makefile" || name == "makefile") && d.Build == "":
			d.Build, d.BuildFile = "make", name
		}
	}
	if len(d.Trees) == 0 {
		d.scanLoose(dir)
	}
	sort.Slice(d.Programs, func(i, j int) bool { return d.Programs[i].Path < d.Programs[j].Path })
	return d, nil
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

func sniffLicense(file string) string {
	data, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	if len(data) > 8192 {
		data = data[:8192]
	}
	text := strings.ToLower(string(data))
	if strings.Contains(text, "gnu general public license") {
		switch {
		case strings.Contains(text, "version 3"):
			return "GPL-3.0"
		case strings.Contains(text, "version 2"):
			return "GPL-2.0"
		}
		return ""
	}
	for _, s := range licenseSigns {
		if strings.Contains(text, s.needle) {
			return s.id
		}
	}
	return ""
}

// elfInfo classifies an ELF file the reader could run.
type elfInfo struct {
	arm       bool
	program   bool // an executable; otherwise a shared library
	interp    string
	problems  []string
	firmware  bool
	isELFFile bool
}

func readELF(file string) elfInfo {
	var info elfInfo
	f, err := os.Open(file)
	if err != nil {
		return info
	}
	magic := make([]byte, 4)
	if n, _ := f.Read(magic); n < 4 || !bytes.Equal(magic, []byte("\x7fELF")) {
		f.Close()
		return info
	}
	f.Close()
	ef, err := elf.Open(file)
	if err != nil {
		return info
	}
	defer ef.Close()
	info.isELFFile = true
	info.arm = ef.Machine == elf.EM_ARM
	if sec := ef.Section(".interp"); sec != nil {
		if b, err := sec.Data(); err == nil {
			info.interp = strings.TrimRight(string(b), "\x00")
		}
	}
	info.program = ef.Type == elf.ET_EXEC || (ef.Type == elf.ET_DYN && info.interp != "")
	info.firmware = !strings.HasPrefix(info.interp, "/opt/")
	if info.arm {
		data, err := os.ReadFile(file)
		if err == nil {
			limit := [2]int{2, 26}
			if !info.firmware {
				limit = [2]int{2, 27}
			}
			info.problems = checkELF(data, limit)
		}
	}
	return info
}

// inspectELF records the ABI problems of an ELF file found inside a tree.
func (d *Detection) inspectELF(root, file string) {
	info := readELF(file)
	if !info.isELFFile || !info.arm {
		return
	}
	rel, _ := filepath.Rel(root, file)
	f := Found{filepath.ToSlash(rel), info.abiNote()}
	if info.program || strings.Contains(path.Base(f.Path), ".so") {
		d.noteABI(info)
	}
	for _, p := range info.problems {
		d.Warnings = append(d.Warnings, f.Path+": "+p)
	}
}

func (i elfInfo) abiNote() string {
	switch {
	case i.interp == "":
		return "ARM program with its libraries built in"
	case i.firmware:
		return "ARM program that uses the reader's own libraries"
	}
	return "ARM program that uses Entware's libraries"
}

func (d *Detection) noteABI(i elfInfo) {
	d.HasARM = true
	switch {
	case i.interp == "":
		// Static programs need no libraries, so they fit either ABI.
	case i.firmware:
		d.ABI = mergeABI(d.ABI, "firmware", d)
	default:
		d.ABI = mergeABI(d.ABI, "entware", d)
	}
}

func mergeABI(have, want string, d *Detection) string {
	if have != "" && have != want {
		d.Warnings = append(d.Warnings, "Some programs use the reader's libraries and some use Entware's. A package can use only one, so split them into two packages.")
		return have
	}
	return want
}

func (d *Detection) scanLoose(root string) {
	filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if de.IsDir() {
			depth := strings.Count(rel, "/")
			if rel != "." && (skipDirs[de.Name()] || strings.HasPrefix(de.Name(), ".") || depth >= 3) {
				return fs.SkipDir
			}
			return nil
		}
		name := de.Name()
		if notPackaged[name] || licenseNames[name] || strings.HasPrefix(name, ".") || strings.HasPrefix(strings.ToLower(name), "readme") {
			return nil
		}
		info := readELF(p)
		switch {
		case info.isELFFile && !info.arm:
			d.Skipped = append(d.Skipped, Found{rel, "a program for another kind of computer, not the reader"})
		case info.isELFFile && info.program:
			d.Programs = append(d.Programs, Found{rel, info.abiNote()})
			d.noteABI(info)
			for _, pr := range info.problems {
				d.Warnings = append(d.Warnings, rel+": "+pr)
			}
		case info.isELFFile:
			d.Libraries = append(d.Libraries, Found{rel, "ARM shared library"})
			d.noteABI(info)
		case isShellScript(p):
			switch {
			case bootHookName.MatchString(name):
				d.BootHooks = append(d.BootHooks, Found{rel, "boot hook, started when the reader boots"})
			case strings.HasPrefix(name, "test") || strings.Contains(name, "_test"):
			default:
				d.Scripts = append(d.Scripts, Found{rel, "shell script"})
			}
		case strings.HasSuffix(name, ".conf"):
			m, warning := parseMenuFile(p, rel)
			if warning != "" {
				d.Warnings = append(d.Warnings, warning)
			}
			if m != nil && d.Menu == nil {
				d.Menu = m
			}
		}
		return nil
	})
}

func isShellScript(file string) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 64)
	n, _ := f.Read(head)
	first, _, _ := bytes.Cut(head[:n], []byte("\n"))
	return bytes.HasPrefix(first, []byte("#!")) && (bytes.Contains(first, []byte("sh")))
}

// parseMenuFile reads a bread-menu registry file: lines of key=value with an
// app_id, exec and service, and optionally an id and name. The warning says
// what the recipe will lack, for a file that is nearly a registry file or
// whose id is unusable.
func parseMenuFile(file, rel string) (*DetectedMenu, string) {
	data, err := os.ReadFile(file)
	if err != nil || len(data) > 4096 {
		return nil, ""
	}
	m := &DetectedMenu{Path: rel}
	seen := map[string]bool{}
	badID := ""
	for _, line := range strings.Split(string(data), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		seen[k] = true
		switch k {
		case "id":
			if n, err := strconv.Atoi(v); err == nil && n >= 100 && n <= 65535 {
				m.ID = n
			} else {
				badID = v
			}
		case "app_id":
			m.AppID = v
		case "name":
			m.Name = v
		case "exec":
			m.Exec = v
		case "service":
			m.Service = v
		case "menu":
			m.Entry = true
		case "extensions":
			m.Extensions = strings.Split(v, "|")
		case "extensions_mode":
			m.ExtensionsMode = v
		}
	}
	if !seen["service"] || !seen["exec"] {
		return nil, ""
	}
	if !seen["app_id"] {
		return nil, rel + " looks like a menu registry file but has no app_id, which bread-menu needs. Add an app_id line and run breadpkg new again, or add a menu step yourself."
	}
	if badID != "" {
		return m, fmt.Sprintf("%s has id=%s, which is not a number from 100 to 65535. The recipe leaves id out, so the reader picks the activity number.", rel, badID)
	}
	return m, ""
}

// installPath says where a detected file belongs on the reader.
func (d *Detection) installPath(name string, f Found, kind string) string {
	base := path.Base(f.Path)
	if d.Menu != nil {
		for _, tok := range strings.Fields(d.Menu.Exec) {
			if strings.HasPrefix(tok, "/") && path.Base(tok) == base && tok != "/opt/bin/bread-app-run" {
				return tok
			}
		}
	}
	switch kind {
	case "program":
		if d.Menu != nil {
			return "/opt/lib/" + name + "/" + base
		}
		return "/opt/bin/" + base
	case "library":
		return "/opt/lib/" + name + "/" + base
	case "bootHook":
		return "/opt/etc/init.d/" + base
	}
	return "/opt/bin/" + base
}
