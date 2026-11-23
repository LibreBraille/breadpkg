package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Stamp adds the target guard and a Bread-Targets field to an .ipk built
// elsewhere. An existing preinst must be one POSIX shell script; the guard
// runs ahead of it inside a subshell.
func Stamp(in, out string, names []string, policy string, t *Targets) error {
	data, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	ipk, err := ParseIPK(data)
	if err != nil {
		return err
	}
	ctl := ipk.controlFile("control")
	if ctl == nil {
		return errors.New("package has no control file")
	}
	fields := ParseControl(string(ctl.Data))
	pkg := FieldValue(fields, "Package")
	if pkg == "" {
		return errors.New("control has no Package field")
	}
	if FieldValue(fields, "Bread-Targets") != "" {
		return errors.New("package is already stamped")
	}
	if err := t.CheckPackage(pkg, names, policy, fields); err != nil {
		return err
	}
	guard, err := t.Guard(pkg, names)
	if err != nil {
		return err
	}
	var control []File
	var preinst []byte
	for _, f := range ipk.Control {
		switch f.Name {
		case "preinst":
			first, _, _ := bytes.Cut(f.Data, []byte("\n"))
			if s := strings.TrimSpace(string(first)); s != "#!/bin/sh" && s != "#!/bin/ash" {
				return errors.New("package preinst must be one POSIX shell script")
			}
			preinst = f.Data
		case "control":
			text := strings.TrimRight(string(f.Data), "\n") + "\nBread-Targets: " + strings.Join(names, " ") + "\n"
			if policy != "" {
				text += "Bread-Policy: " + policy + "\n"
			}
			control = append(control, File{Name: f.Name, Mode: f.Mode, Data: []byte(text)})
		default:
			control = append(control, f)
		}
	}
	control = append(control, File{Name: "preinst", Mode: 0o755, Data: ChainPreinst(guard, preinst)})
	// The data archive is kept exactly as it is.
	b, err := WriteIPKRaw(control, ipk.DataGz)
	if err != nil {
		return err
	}
	if out == "" {
		out = in
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", out, err)
	}
	return nil
}
