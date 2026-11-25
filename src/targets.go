package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"breadpkg"
)

// Targets is targets.json (schema 1): the readers, firmware and policies
// breadpkg knows about. A copy ships inside breadpkg, and a file in the same
// shape can replace it.
type Targets struct {
	Schema   int               `json:"schema"`
	Platform Platform          `json:"platform"`
	Targets  map[string]Target `json:"targets"`
	// Names no package may use, and the hardware profiles packages can opt into.
	Retired  []string                  `json:"retired"`
	Policies map[string]HardwarePolicy `json:"policies"`

	// Key order from the file, which the target selector keeps.
	TargetOrder []string `json:"-"`
	ModelOrder  []string `json:"-"`
}

type Platform struct {
	Name     string            `json:"name"`
	Models   map[string]string `json:"models"`
	Products map[string]string `json:"products"`
}

type Target struct {
	Description string   `json:"description"`
	Models      []string `json:"models"`
	Products    []string `json:"products"`
	Versions    []string `json:"versions"`
}

// objectKeys returns the keys of a JSON object in file order.
func objectKeys(raw json.RawMessage) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return keys
		}
		keys = append(keys, tok.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return keys
		}
	}
	return keys
}

var (
	modelPattern   = regexp.MustCompile(`^_[A-Z0-9]+$`)
	productPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
	tversionRe     = regexp.MustCompile(`^[A-Za-z0-9._]+$`)
	targetNameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
)

// builtinTargets is the targets.json that ships inside breadpkg, so a build
// needs no extra file.
var builtinTargets = breadpkg.Targets

// LoadTargets reads a targets.json file.
func LoadTargets(path string) (*Targets, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseTargets(data, path)
}

// ResolveTargets returns the targets to use: the file named by file or by
// $BREADPKG_TARGETS if there is one, and otherwise the list built into
// breadpkg. It also returns the JSON that was read.
func ResolveTargets(file string) (*Targets, []byte, error) {
	if file == "" {
		file = os.Getenv("BREADPKG_TARGETS")
	}
	data := builtinTargets
	name := "the targets built into breadpkg"
	if file != "" {
		var err error
		if data, err = os.ReadFile(file); err != nil {
			return nil, nil, targetsFileError(err)
		}
		name = file
	}
	t, err := parseTargets(data, name)
	return t, data, err
}

// Describe lists the targets and policies in words.
func (t *Targets) Describe(w io.Writer) {
	order := t.TargetOrder
	if len(order) == 0 {
		order = sortedKeys(t.Targets)
	}
	fmt.Fprintln(w, "Targets (the firmware a package supports):")
	for _, n := range order {
		fmt.Fprintf(w, "  %-24s %s\n", n, t.Targets[n].Description)
	}
	if len(t.Policies) > 0 {
		fmt.Fprintln(w, "\nPolicies (hardware a package can be limited to):")
		for _, n := range sortedKeys(t.Policies) {
			fmt.Fprintf(w, "  %-24s %s\n", n, t.Policies[n].Description)
		}
	}
}

var unknownJSONField = regexp.MustCompile(`unknown field "([^"]+)"`)

func parseTargets(data []byte, path string) (*Targets, error) {
	var t Targets
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		if m := unknownJSONField.FindStringSubmatch(err.Error()); m != nil {
			return nil, fmt.Errorf("%s: %q is not a field of the targets file", path, m[1])
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if t.Schema != 1 {
		return nil, fmt.Errorf("%s: unsupported targets schema %d", path, t.Schema)
	}
	for m := range t.Platform.Models {
		if !modelPattern.MatchString(m) {
			return nil, fmt.Errorf("invalid model %s", m)
		}
	}
	for p := range t.Platform.Products {
		if !productPattern.MatchString(p) {
			return nil, fmt.Errorf("invalid product %s", p)
		}
	}
	for name, tg := range t.Targets {
		if !targetNameRe.MatchString(name) {
			return nil, fmt.Errorf("invalid target name %s", name)
		}
		if tg.Description == "" {
			return nil, fmt.Errorf("target needs a description: %s", name)
		}
		for _, m := range tg.Models {
			if _, ok := t.Platform.Models[m]; !ok {
				return nil, fmt.Errorf("%s: %s is not a known model", name, m)
			}
		}
		for _, p := range tg.Products {
			if _, ok := t.Platform.Products[p]; !ok {
				return nil, fmt.Errorf("%s: %s is not a known product", name, p)
			}
		}
		for _, v := range tg.Versions {
			if !tversionRe.MatchString(v) {
				return nil, fmt.Errorf("%s: invalid version %s", name, v)
			}
		}
		if (tg.Models != nil && len(tg.Models) == 0) || (tg.Products != nil && len(tg.Products) == 0) ||
			(tg.Versions != nil && len(tg.Versions) == 0) {
			return nil, fmt.Errorf("%s: an empty list never matches; omit it instead", name)
		}
	}
	for name, p := range t.Policies {
		if err := p.validate(name, &t); err != nil {
			return nil, fmt.Errorf("%s: policy %w", path, err)
		}
	}
	var raw struct {
		Platform struct{ Models json.RawMessage }
		Targets  json.RawMessage
	}
	if err := json.Unmarshal(data, &raw); err == nil {
		t.ModelOrder, t.TargetOrder = objectKeys(raw.Platform.Models), objectKeys(raw.Targets)
	}
	return &t, nil
}

// Patterns returns shell case patterns over "model/product/version";
// omitted fields match anything.
func (tg Target) Patterns() []string {
	or := func(l []string) []string {
		if len(l) == 0 {
			return []string{"*"}
		}
		return l
	}
	var out []string
	for _, m := range or(tg.Models) {
		for _, p := range or(tg.Products) {
			for _, v := range or(tg.Versions) {
				out = append(out, m+"/"+p+"/"+v)
			}
		}
	}
	return out
}

const skipOffline = "[ -z \"${IPKG_INSTROOT:-${OPKG_INSTROOT:-}}\" ] || exit 0\n"

// Guard returns the install-time check for the named targets.
func (t *Targets) Guard(pkg string, names []string) ([]byte, error) {
	var accepted, supported []string
	for _, n := range names {
		tg, ok := t.Targets[n]
		if !ok {
			return nil, fmt.Errorf("unknown target %q", n)
		}
		accepted = append(accepted, tg.Patterns()...)
		supported = append(supported, tg.Description)
	}
	sup := strings.ReplaceAll(strings.Join(supported, "; "), "'", `'\''`)
	return []byte(`#!/bin/sh
# Generated by breadpkg: install only on units in this package's targets.
set -eu
` + skipOffline + `model=$(/usr/sbin/readEeprom -m 2>/dev/null) || model=
product= version=
if [ -r /etc/sw-versions ]; then
    read -r product version _ </etc/sw-versions || :
fi
case "$model/$product/$version" in
    ` + strings.Join(accepted, "|") + `) exit 0 ;;
esac
echo '` + pkg + ` supports only: ` + sup + `.' >&2
echo "This unit: ${model:-unknown model} ${product:-unknown firmware} ${version:-unknown build}." >&2
exit 1
`), nil
}

// ChainPreinst wraps the guard in a subshell ahead of an existing preinst,
// so the guard's options and exits stay out of the package's own script.
func ChainPreinst(guard, preinst []byte) []byte {
	if preinst == nil {
		return guard
	}
	out := []byte("#!/bin/sh\n" + skipOffline + "(\n")
	out = append(out, guard...)
	out = append(out, []byte(") || exit $?\n")...)
	return append(out, preinst...)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
