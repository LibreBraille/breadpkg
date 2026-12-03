package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type feedPackage struct {
	Version  string   `json:"version"`
	Filename string   `json:"filename"`
	SHA256   string   `json:"sha256"`
	Targets  []string `json:"targets"`
}

type feedTarget struct {
	Description string   `json:"description"`
	Packages    []string `json:"packages"`
}

type feedManifest struct {
	Targets  map[string]feedTarget  `json:"targets"`
	Packages map[string]feedPackage `json:"packages"`
}

// FeedOptions changes how Feed treats its inputs.
type FeedOptions struct {
	// Newest keeps only the highest version when the inputs hold several
	// versions of one package, instead of refusing them. The older versions
	// are not checked against the targets.
	Newest bool
}

// Feed builds one opkg feed per target from packages that name their targets
// in a Bread-Targets field. Each feed directory holds the packages for that
// target plus Packages and Packages.gz; index.json at the top lists them all.
// Inputs are .ipk files or directories of them. A previous feed in out, which
// has an index.json, is replaced.
func Feed(out string, inputs []string, t *Targets) error {
	return FeedWith(out, inputs, t, FeedOptions{})
}

// FeedWith is Feed with options.
func FeedWith(out string, inputs []string, t *Targets, opts FeedOptions) error {
	var files []string
	for _, in := range inputs {
		if st, err := os.Stat(in); err == nil && st.IsDir() {
			found, _ := filepath.Glob(filepath.Join(in, "*.ipk"))
			files = append(files, found...)
		} else {
			files = append(files, in)
		}
	}
	if len(files) == 0 {
		return fmt.Errorf("no .ipk files given")
	}
	sort.Strings(files)

	type pkg struct {
		file   string
		data   []byte
		fields []Field
		names  []string
	}
	var pkgs []pkg
	kept := map[string]int{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		fields, err := readIPKControl(f, data)
		if err != nil {
			return err
		}
		name := FieldValue(fields, "Package")
		names := strings.Fields(FieldValue(fields, "Bread-Targets"))
		if at, dup := kept[name]; dup {
			other := pkgs[at]
			if !opts.Newest {
				return fmt.Errorf("%s and %s are both %s; a feed has one version of each package", filepath.Base(other.file), filepath.Base(f), name)
			}
			switch c := CompareVersions(FieldValue(fields, "Version"), FieldValue(other.fields, "Version")); {
			case c == 0:
				return fmt.Errorf("%s and %s are both %s %s", filepath.Base(other.file), filepath.Base(f), name, FieldValue(fields, "Version"))
			case c > 0:
				pkgs[at] = pkg{f, data, fields, names}
			}
			continue
		}
		kept[name] = len(pkgs)
		pkgs = append(pkgs, pkg{f, data, fields, names})
	}
	for _, p := range pkgs {
		if len(p.names) == 0 {
			return fmt.Errorf("%s has no Bread-Targets; build it with breadpkg or run breadpkg stamp first", filepath.Base(p.file))
		}
		if err := t.CheckPackage(FieldValue(p.fields, "Package"), p.names, FieldValue(p.fields, "Bread-Policy"), p.fields); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(p.file), err)
		}
	}

	if _, err := os.Stat(out); err == nil {
		if _, err := os.Stat(filepath.Join(out, "index.json")); err != nil {
			return fmt.Errorf("%s exists but is not a generated feed directory", out)
		}
		if err := os.RemoveAll(out); err != nil {
			return err
		}
	}
	index := feedManifest{Targets: map[string]feedTarget{}, Packages: map[string]feedPackage{}}
	entries := map[string][]indexEntry{}
	for target := range t.Targets {
		if err := os.MkdirAll(filepath.Join(out, target), 0o755); err != nil {
			return err
		}
		entries[target] = nil
	}
	for _, p := range pkgs {
		name, filename := FieldValue(p.fields, "Package"), filepath.Base(p.file)
		for _, target := range p.names {
			if _, ok := t.Targets[target]; !ok {
				return fmt.Errorf("%s: unknown target %q", filename, target)
			}
			if err := os.WriteFile(filepath.Join(out, target, filename), p.data, 0o644); err != nil {
				return err
			}
			entries[target] = append(entries[target], newIndexEntry(p.fields, filename, p.data))
		}
		index.Packages[name] = feedPackage{FieldValue(p.fields, "Version"), filename, sum(p.data), p.names}
	}
	for target, tg := range t.Targets {
		if err := writeIndex(filepath.Join(out, target), entries[target]); err != nil {
			return err
		}
		var names []string
		for name, p := range index.Packages {
			for _, n := range p.Targets {
				if n == target {
					names = append(names, name)
				}
			}
		}
		sort.Strings(names)
		index.Targets[target] = feedTarget{tg.Description, names}
	}
	b, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "index.json"), append(b, '\n'), 0o644)
}
