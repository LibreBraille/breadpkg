package main

import (
	"fmt"
	"regexp"
	"strings"
)

// A policy is a named hardware profile in the targets list. A package opts in by
// naming one in its recipe (policy: nls); every target it then lists must stay
// within the profile. breadpkg knows no policy or package names itself.
//
//	"policies": {
//	  "aph": {"description": "APH Chameleon and Mantis", "models": ["_APHBT20", "_APHQT40"]},
//	  "mantis-fw": {"models": ["_APHQT40"], "versions": ["2.6.0_build5120"]}
//	}
//
// A target is within a policy when, for each of models, products and versions
// that the policy lists, the target lists values and all of them are in the
// policy. A target that leaves one out matches every value, so it is wider
// than any policy that restricts that field.
type HardwarePolicy struct {
	Description string   `json:"description"`
	Models      []string `json:"models"`
	Products    []string `json:"products"`
	Versions    []string `json:"versions"`
}

func (p HardwarePolicy) validate(name string, t *Targets) error {
	if !targetNameRe.MatchString(name) {
		return fmt.Errorf("invalid policy name %s", name)
	}
	if len(p.Models) == 0 && len(p.Products) == 0 && len(p.Versions) == 0 {
		return fmt.Errorf("%s: a policy must limit models, products or versions", name)
	}
	for _, m := range p.Models {
		if _, ok := t.Platform.Models[m]; !ok {
			return fmt.Errorf("%s: %s is not a known model", name, m)
		}
	}
	for _, pr := range p.Products {
		if _, ok := t.Platform.Products[pr]; !ok {
			return fmt.Errorf("%s: %s is not a known product", name, pr)
		}
	}
	for _, v := range p.Versions {
		if !tversionRe.MatchString(v) {
			return fmt.Errorf("%s: invalid version %s", name, v)
		}
	}
	return nil
}

// within reports the first field in which the target is wider than the policy.
func (p HardwarePolicy) within(tg Target) string {
	for _, f := range []struct {
		name         string
		policy, have []string
	}{{"models", p.Models, tg.Models}, {"products", p.Products, tg.Products}, {"versions", p.Versions, tg.Versions}} {
		if len(f.policy) == 0 {
			continue
		}
		if len(f.have) == 0 {
			return f.name + " (matches any)"
		}
		allowed := map[string]bool{}
		for _, v := range f.policy {
			allowed[v] = true
		}
		for _, v := range f.have {
			if !allowed[v] {
				return fmt.Sprintf("%s (%s)", f.name, v)
			}
		}
	}
	return ""
}

var relationName = regexp.MustCompile(`^\s*([A-Za-z0-9+_.-]+)`)

// CheckPackage applies the targets list to one package: the package may not use a
// retired name or relation, and if it names a policy, every target it lists
// must be within that policy. The control fields may be nil.
func (t *Targets) CheckPackage(pkg string, targets []string, policy string, control []Field) error {
	retired := map[string]bool{}
	for _, r := range t.Retired {
		retired[strings.ToLower(r)] = true
	}
	if retired[strings.ToLower(pkg)] {
		return fmt.Errorf("%s: retired package names are not allowed", pkg)
	}
	for _, f := range control {
		switch strings.ToLower(f.Name) {
		case "provides", "replaces", "conflicts":
			for _, rel := range strings.FieldsFunc(f.Value, func(r rune) bool { return r == ',' || r == '|' }) {
				if m := relationName.FindStringSubmatch(rel); m != nil && retired[strings.ToLower(m[1])] {
					return fmt.Errorf("%s: %s names the retired package %s", pkg, f.Name, m[1])
				}
			}
		}
	}
	if policy == "" {
		return nil
	}
	pol, ok := t.Policies[policy]
	if !ok {
		return fmt.Errorf("%s: unknown policy %q", pkg, policy)
	}
	if len(targets) == 0 {
		return fmt.Errorf("%s: policy %s needs the package to name targets", pkg, policy)
	}
	for _, name := range targets {
		tg, ok := t.Targets[name]
		if !ok {
			return fmt.Errorf("unknown target %q", name)
		}
		if wider := pol.within(tg); wider != "" {
			return fmt.Errorf("%s: target %s is wider than policy %s: %s", pkg, name, policy, wider)
		}
	}
	return nil
}
