package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// indexEntry is one package's stanza in a Packages file.
type indexEntry struct {
	name, version, text string
}

// newIndexEntry builds the stanza Entware's feeds use: the control fields
// except Description, then Filename, Size and SHA256sum, then Description.
func newIndexEntry(fields []Field, filename string, data []byte) indexEntry {
	var b strings.Builder
	var desc string
	for _, fl := range fields {
		if strings.EqualFold(fl.Name, "Description") {
			desc = fl.Value
			continue
		}
		fmt.Fprintf(&b, "%s: %s\n", fl.Name, fl.Value)
	}
	fmt.Fprintf(&b, "Filename: %s\nSize: %d\nSHA256sum: %s\n", filename, len(data), sum(data))
	if desc != "" {
		fmt.Fprintf(&b, "Description: %s\n", desc)
	}
	return indexEntry{FieldValue(fields, "Package"), FieldValue(fields, "Version"), b.String()}
}

// writeIndex writes Packages and Packages.gz into dir. Output is deterministic.
func writeIndex(dir string, entries []indexEntry) error {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].name != entries[j].name {
			return entries[i].name < entries[j].name
		}
		return CompareVersions(entries[i].version, entries[j].version) < 0
	})
	var out bytes.Buffer
	for i, e := range entries {
		if i > 0 {
			out.WriteString("\n")
		}
		out.WriteString(e.text)
	}
	if err := os.WriteFile(filepath.Join(dir, "Packages"), out.Bytes(), 0o644); err != nil {
		return err
	}
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, 9)
	zw.Write(out.Bytes())
	zw.Close()
	return os.WriteFile(filepath.Join(dir, "Packages.gz"), gz.Bytes(), 0o644)
}

// readIPKControl returns a package's control fields.
func readIPKControl(file string, data []byte) ([]Field, error) {
	ipk, err := ParseIPK(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(file), err)
	}
	ctl := ipk.controlFile("control")
	if ctl == nil {
		return nil, fmt.Errorf("%s: no control file", filepath.Base(file))
	}
	return ParseControl(string(ctl.Data)), nil
}

// Index writes Packages and Packages.gz for the .ipk files in dir.
func Index(dir string) error {
	files, err := filepath.Glob(filepath.Join(dir, "*.ipk"))
	if err != nil {
		return err
	}
	var entries []indexEntry
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		fields, err := readIPKControl(f, data)
		if err != nil {
			return err
		}
		entries = append(entries, newIndexEntry(fields, filepath.Base(f), data))
	}
	return writeIndex(dir, entries)
}
