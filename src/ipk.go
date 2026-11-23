package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// File is one entry of a package archive. Name has no leading "./".
// A non-empty Link makes it a symlink to that target, with no data.
type File struct {
	Name string
	Mode int64
	Data []byte
	Link string
}

// sourceDate returns the fixed timestamp for every archive entry.
func sourceDate() time.Time {
	if v := os.Getenv("SOURCE_DATE_EPOCH"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return time.Unix(n, 0).UTC()
		}
	}
	return time.Unix(0, 0).UTC()
}

// tarGz writes a deterministic gzip tar: sorted entries, parent directories
// at 0755, root ownership, a fixed mtime and no gzip name or timestamp.
func tarGz(files []File) ([]byte, error) {
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	mtime := sourceDate()
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, 9)
	tw := tar.NewWriter(zw)
	dirs := map[string]bool{}
	write := func(h *tar.Header, data []byte) error {
		h.Format = tar.FormatGNU
		h.ModTime = mtime
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	for _, f := range files {
		var parents []string
		for d := path.Dir(f.Name); d != "." && d != "/"; d = path.Dir(d) {
			parents = append(parents, d)
		}
		for i := len(parents) - 1; i >= 0; i-- {
			if !dirs[parents[i]] {
				dirs[parents[i]] = true
				if err := write(&tar.Header{Typeflag: tar.TypeDir, Name: "./" + parents[i] + "/", Mode: 0o755}, nil); err != nil {
					return nil, err
				}
			}
		}
		h := &tar.Header{Typeflag: tar.TypeReg, Name: "./" + f.Name, Mode: f.Mode, Size: int64(len(f.Data))}
		if f.Link != "" {
			h = &tar.Header{Typeflag: tar.TypeSymlink, Name: "./" + f.Name, Linkname: f.Link, Mode: 0o777}
		}
		if err := write(h, f.Data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// WriteIPK assembles debian-binary, data.tar.gz and control.tar.gz.
func WriteIPK(control, data []File) ([]byte, error) {
	ctl, err := tarGz(append([]File(nil), control...))
	if err != nil {
		return nil, err
	}
	dat, err := tarGz(append([]File(nil), data...))
	if err != nil {
		return nil, err
	}
	return writeOuter(ctl, dat)
}

// WriteIPKRaw reuses an existing data.tar.gz byte for byte, so symlinks and
// directory entries in a foreign package survive.
func WriteIPKRaw(control []File, dataGz []byte) ([]byte, error) {
	ctl, err := tarGz(append([]File(nil), control...))
	if err != nil {
		return nil, err
	}
	return writeOuter(ctl, dataGz)
}

func writeOuter(ctl, dat []byte) ([]byte, error) {
	// Entware's own packages use this order: debian-binary, data, control.
	mtime := sourceDate()
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, 9)
	tw := tar.NewWriter(zw)
	for _, f := range []File{{Name: "debian-binary", Mode: 0o644, Data: []byte("2.0\n")}, {Name: "data.tar.gz", Mode: 0o644, Data: dat}, {Name: "control.tar.gz", Mode: 0o644, Data: ctl}} {
		h := &tar.Header{Typeflag: tar.TypeReg, Name: "./" + f.Name, Mode: f.Mode, Size: int64(len(f.Data)),
			Format: tar.FormatGNU, ModTime: mtime}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.Data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// IPK is a parsed package.
type IPK struct {
	Control []File // control.tar.gz members
	Data    []File // files and symlinks in data.tar.gz (symlinks have no data)
	DataGz  []byte // data.tar.gz as stored
}

func readTarGz(b []byte, regularOnly bool) ([]File, error) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	var out []File
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg && (regularOnly || h.Typeflag != tar.TypeSymlink) {
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(path.Clean(h.Name), "./")
		out = append(out, File{Name: name, Mode: h.Mode, Data: data, Link: h.Linkname})
	}
}

func ParseIPK(b []byte) (*IPK, error) {
	outer, err := readTarGz(b, true)
	if err != nil {
		return nil, fmt.Errorf("not an ipk (gzip tar expected): %w", err)
	}
	var ipk IPK
	var haveControl, haveData bool
	for _, f := range outer {
		switch f.Name {
		case "control.tar.gz":
			haveControl = true
			if ipk.Control, err = readTarGz(f.Data, true); err != nil {
				return nil, err
			}
		case "data.tar.gz":
			haveData = true
			ipk.DataGz = f.Data
			if ipk.Data, err = readTarGz(f.Data, false); err != nil {
				return nil, err
			}
		}
	}
	if !haveControl || !haveData {
		return nil, fmt.Errorf("ipk lacks control.tar.gz or data.tar.gz")
	}
	return &ipk, nil
}

func (p *IPK) controlFile(name string) *File {
	for i := range p.Control {
		if p.Control[i].Name == name {
			return &p.Control[i]
		}
	}
	return nil
}

// Field is one control-file field in file order.
type Field struct{ Name, Value string }

// ParseControl reads one control stanza; continuation lines are kept
// verbatim after a newline.
func ParseControl(text string) []Field {
	var out []Field
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if line == "" {
			break
		}
		if (line[0] == ' ' || line[0] == '\t') && len(out) > 0 {
			out[len(out)-1].Value += "\n" + line
			continue
		}
		if i := strings.Index(line, ":"); i > 0 {
			out = append(out, Field{line[:i], strings.TrimSpace(line[i+1:])})
		}
	}
	return out
}

// ParseControlStanzas splits a Packages file into one field list per package.
func ParseControlStanzas(text string) [][]Field {
	var out [][]Field
	for _, stanza := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		if fields := ParseControl(stanza); len(fields) > 0 {
			out = append(out, fields)
		}
	}
	return out
}

func FieldValue(fields []Field, name string) string {
	for _, f := range fields {
		if strings.EqualFold(f.Name, name) {
			return f.Value
		}
	}
	return ""
}

func formatDescription(d string) string {
	lines := strings.Split(strings.TrimSpace(d), "\n")
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "" {
			lines[i] = " ."
		} else {
			lines[i] = " " + strings.TrimRight(lines[i], " ")
		}
	}
	return strings.Join(lines, "\n")
}
