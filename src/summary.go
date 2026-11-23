package main

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// Summary describes a package that was just built.
type Summary struct {
	Path        string
	Name        string
	Version     string
	Arch        string
	Size        int
	Files       []File
	Depends     []string
	Scripts     []string
	Works       []string // descriptions of the targets
	Policy      string
	RebootAfter bool
}

func newSummary(path string, u *unit, ipk []byte, t *Targets) Summary {
	s := Summary{Path: path, Name: u.pkg.Name, Version: string(u.pkg.Version), Arch: u.pkg.Arch, Size: len(ipk),
		Policy: u.pkg.Policy, RebootAfter: u.pkg.RebootRequired}
	if parsed, err := ParseIPK(ipk); err == nil {
		s.Files = parsed.Data
		for _, f := range parsed.Control {
			if f.Name != "control" {
				s.Scripts = append(s.Scripts, f.Name)
			}
		}
		fields := ParseControl(string(parsed.controlFile("control").Data))
		if d := FieldValue(fields, "Depends"); d != "" {
			s.Depends = strings.Split(d, ", ")
		}
	}
	sort.Strings(s.Scripts)
	for _, name := range u.pkg.Targets {
		if tg, ok := t.Targets[name]; ok {
			s.Works = append(s.Works, tg.Description)
		}
	}
	return s
}

func humanSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

var scriptNotes = map[string]string{
	"preinst":  "preinst (refuses to install on other firmware)",
	"postinst": "postinst",
	"prerm":    "prerm",
	"postrm":   "postrm",
}

// Print writes a short report. With verbose it lists every file.
func (s Summary) Print(w io.Writer, verbose bool) {
	files, links, bytes := 0, 0, 0
	for _, f := range s.Files {
		switch {
		case f.Link != "":
			links++
		case f.Mode != 0:
			files++
			bytes += len(f.Data)
		}
	}
	fmt.Fprintf(w, "Built %s %s for %s\n", s.Name, s.Version, s.Arch)
	fmt.Fprintf(w, "  Package:   %s (%s)\n", s.Path, humanSize(s.Size))
	line := fmt.Sprintf("%d file", files)
	if files != 1 {
		line += "s"
	}
	line += " (" + humanSize(bytes) + ")"
	if links > 0 {
		line += fmt.Sprintf(" and %d symlink", links)
		if links != 1 {
			line += "s"
		}
	}
	fmt.Fprintf(w, "  Installs:  %s\n", line)
	shown := 0
	for _, f := range s.Files {
		if f.Mode == 0 {
			continue
		}
		if !verbose && shown >= 8 {
			fmt.Fprintf(w, "             ... and %d more (use -v to list them all)\n", files+links-shown)
			break
		}
		shown++
		if f.Link != "" {
			fmt.Fprintf(w, "             /%s -> %s\n", f.Name, f.Link)
		} else {
			fmt.Fprintf(w, "             /%s\n", f.Name)
		}
	}
	if len(s.Depends) > 0 {
		fmt.Fprintf(w, "  Needs:     %s\n", strings.Join(s.Depends, ", "))
	}
	if len(s.Works) > 0 {
		works := s.Works
		if len(works) > 4 {
			works = append(append([]string(nil), works[:4]...), fmt.Sprintf("and %d more", len(s.Works)-4))
		}
		fmt.Fprintf(w, "  Works on:  %s\n", strings.Join(works, "; "))
	}
	if s.Policy != "" {
		fmt.Fprintf(w, "  Policy:    %s\n", s.Policy)
	}
	var notes []string
	for _, name := range s.Scripts {
		if n, ok := scriptNotes[name]; ok {
			notes = append(notes, n)
		}
	}
	if len(notes) > 0 {
		fmt.Fprintf(w, "  Scripts:   %s\n", strings.Join(notes, ", "))
	}
	if s.RebootAfter {
		fmt.Fprintln(w, "  The reader needs a reboot after installing or removing it.")
	}
}
