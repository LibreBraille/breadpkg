package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Plain-English versions of the errors a newcomer is most likely to hit.

// yamlTypes maps the Go types a recipe decodes into to how we talk about them.
var yamlTypes = map[string]struct {
	what string
	t    reflect.Type
}{
	"Recipe":        {"the top level", reflect.TypeOf(Recipe{})},
	"Package":       {"package", reflect.TypeOf(Package{})},
	"Source":        {"a source", reflect.TypeOf(Source{})},
	"Step":          {"a pipeline step", reflect.TypeOf(Step{})},
	"Subpackage":    {"a subpackage", reflect.TypeOf(Subpackage{})},
	"installWith":   {"the install step", reflect.TypeOf(installWith{})},
	"symlinkWith":   {"the symlink step", reflect.TypeOf(symlinkWith{})},
	"checksumsWith": {"the checksums step", reflect.TypeOf(checksumsWith{})},
	"menuWith":      {"the menu step", reflect.TypeOf(menuWith{})},
	"speechWith":    {"the speech-provider step", reflect.TypeOf(speechWith{})},
}

func yamlKeys(t reflect.Type) []string {
	var keys []string
	for i := 0; i < t.NumField(); i++ {
		tag := strings.Split(t.Field(i).Tag.Get("yaml"), ",")[0]
		if tag != "" && tag != "-" {
			keys = append(keys, tag)
		}
	}
	return keys
}

var (
	unknownFieldRe = regexp.MustCompile(`^(?:line (\d+): )?field (\S+) not found in type main\.(\w+)$`)
	wrongTypeRe    = regexp.MustCompile("^(?:line (\\d+): )?cannot unmarshal !!(\\w+) `([^`]*)` into (\\S+)$")
	lineRe         = regexp.MustCompile(`^(?:yaml: )?(?:unmarshal errors:\s*)?line (\d+): (.*)$`)
)

func goTypeWords(t string) string {
	switch {
	case t == "bool":
		return "true or false"
	case strings.HasPrefix(t, "int"):
		return "a number"
	case strings.HasPrefix(t, "[]"):
		return "a list"
	case t == "string" || t == "main.QuotedString":
		return "text"
	}
	return t
}

// friendlyYAML rewrites go-yaml's decode errors. Line numbers are left out when
// withLines is false, as they are for a step's with block, which was re-encoded.
func friendlyYAML(err error, withLines bool) error {
	var te *yaml.TypeError
	if errors.As(err, &te) {
		var out []string
		for _, msg := range te.Errors {
			line := ""
			add := func(l, text string) {
				if l != "" && withLines {
					line = "line " + l + ": "
				}
				out = append(out, line+text)
			}
			if m := unknownFieldRe.FindStringSubmatch(msg); m != nil {
				kind, ok := yamlTypes[m[3]]
				if !ok {
					add(m[1], fmt.Sprintf("%q is not a field here", m[2]))
					continue
				}
				keys := yamlKeys(kind.t)
				sort.Strings(keys)
				add(m[1], fmt.Sprintf("%q is not a field of %s. The fields are: %s", m[2], kind.what, strings.Join(keys, ", ")))
				continue
			}
			if m := wrongTypeRe.FindStringSubmatch(msg); m != nil {
				add(m[1], fmt.Sprintf("%q should be %s", m[3], goTypeWords(m[4])))
				continue
			}
			out = append(out, strings.TrimPrefix(msg, "yaml: "))
		}
		return errors.New(strings.Join(out, "\n"))
	}
	if err == nil {
		return nil
	}
	msg := err.Error()
	if m := lineRe.FindStringSubmatch(msg); m != nil {
		text := m[2]
		hint := ""
		switch {
		case strings.Contains(text, "cannot start any token") || strings.Contains(text, "tab"):
			hint = " YAML indents with spaces, never tabs."
		case strings.Contains(text, "mapping values are not allowed"):
			hint = " Check the indentation, and quote any value that contains a colon."
		case strings.Contains(text, "did not find expected"):
			hint = " Check the indentation and that every list item starts with a dash."
		}
		if withLines {
			return fmt.Errorf("line %s: %s.%s", m[1], text, hint)
		}
		return fmt.Errorf("%s.%s", text, hint)
	}
	return errors.New(strings.TrimPrefix(msg, "yaml: "))
}

// stepFailure explains a failed runs step.
func stepFailure(n int, script string, err error) error {
	first := strings.TrimSpace(strings.SplitN(strings.TrimSpace(script), "\n", 2)[0])
	if len(first) > 60 {
		first = first[:57] + "..."
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		hint := ""
		switch exit.ExitCode() {
		case 127:
			hint = " A command in it was not found. Is the tool installed and on your PATH?"
		case 126:
			hint = " A file in it is not executable."
		}
		return fmt.Errorf("step %d (runs: %s) failed with exit status %d.%s Its output is above.", n, first, exit.ExitCode(), hint)
	}
	var notFound *exec.Error
	if errors.As(err, &notFound) {
		return fmt.Errorf("step %d (runs: %s) could not start: sh was not found. Install a POSIX shell, or run breadpkg under WSL.", n, first)
	}
	return fmt.Errorf("step %d (runs: %s): %w", n, first, err)
}

// targetsFileError explains a missing or broken targets file.
func targetsFileError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("can't find the targets file named by -targets or BREADPKG_TARGETS. Pass -targets path/to/targets.json, or leave both unset to use the list built into breadpkg")
	}
	return fmt.Errorf("targets file: %w", err)
}
