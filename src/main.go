package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const usage = `breadpkg builds Openbread packages for Entware's opkg.

Usage:
  breadpkg build [-targets FILE] [-o DIR] [-no-test] [-v] [-feed PATH]... [DIR]
  breadpkg lint [-targets FILE] [-feed PATH]... FILE.ipk...
  breadpkg checksum [DIR]
  breadpkg new [-type TYPE] [-url TARBALL] [-targets FILE] [-yes] [NAME]
  breadpkg index FEEDDIR
  breadpkg feed -targets FILE -o OUTDIR [-newest] PACKAGE...
  breadpkg targets [-json]
  breadpkg stamp -targets FILE -for a,b [-policy NAME] [-o OUT] FILE.ipk
  breadpkg version

A recipe is package.yaml in DIR (default: the current directory). The targets
built into breadpkg are used unless you pass -targets FILE or set $BREADPKG_TARGETS.
`

// loadTargetsOpt returns the targets from the flag or $BREADPKG_TARGETS, or
// the list built into breadpkg.
func loadTargetsOpt(flagValue string) (*Targets, error) {
	t, _, err := ResolveTargets(flagValue)
	return t, err
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "breadpkg:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("no command given")
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	var feeds multi
	targets := fs.String("targets", "", "targets.json")
	out := fs.String("o", "", "output directory (build) or file (stamp)")
	noTest := fs.Bool("no-test", false, "skip the test steps")
	forTargets := fs.String("for", "", "comma-separated target names (stamp)")
	policy := fs.String("policy", "", "policy name from the targets list (stamp)")
	kind := fs.String("type", "", "package type for new: script, app, boot-hook or speech-engine")
	sourceURL := fs.String("url", "", "a source tarball to build from (new)")
	yes := fs.Bool("yes", false, "new: accept the defaults without asking")
	asJSON := fs.Bool("json", false, "targets: print the targets.json in use")
	verbose := fs.Bool("v", false, "build: list every file in the package")
	newest := fs.Bool("newest", false, "feed: keep only the highest version of each package")
	fs.Var(&feeds, "feed", "feed directory or Packages file (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	dir := "."
	if len(rest) > 0 && (cmd == "build" || cmd == "checksum") {
		dir = rest[0]
	}
	switch cmd {
	case "build":
		outputs, err := Build(dir, BuildOptions{TargetsFile: *targets, OutDir: *out, NoTest: *noTest, Feeds: feeds,
			Report: func(s Summary) { s.Print(os.Stderr, *verbose) }})
		for _, o := range outputs {
			fmt.Println(o)
		}
		return err
	case "lint":
		if len(rest) == 0 {
			return fmt.Errorf("lint needs at least one .ipk")
		}
		t, err := loadTargetsOpt(*targets)
		if err != nil {
			return err
		}
		failed := false
		for _, f := range rest {
			problems, err := LintFile(f, LintOptions{Feeds: feeds, Targets: t})
			if err != nil {
				return err
			}
			for _, p := range problems {
				fmt.Printf("%s: %s\n", filepath.Base(f), p)
				failed = true
			}
		}
		if failed {
			return fmt.Errorf("lint found problems")
		}
		return nil
	case "checksum":
		return Checksum(dir)
	case "new":
		if len(rest) > 1 {
			return fmt.Errorf("usage: breadpkg new [NAME]")
		}
		t, err := loadTargetsOpt(*targets)
		if err != nil {
			return err
		}
		opts := NewOptions{Type: *kind, URL: *sourceURL, Targets: t, Interactive: !*yes && isTerminal(os.Stdin)}
		if len(rest) == 1 {
			opts.Dir = rest[0]
		}
		return New(opts, os.Stdin, os.Stdout)
	case "index":
		if len(rest) != 1 {
			return fmt.Errorf("usage: breadpkg index FEEDDIR")
		}
		return Index(rest[0])
	case "feed":
		t, err := loadTargetsOpt(*targets)
		if err != nil {
			return err
		}
		if t == nil || *out == "" || len(rest) == 0 {
			return fmt.Errorf("usage: breadpkg feed -targets FILE -o OUTDIR [-newest] PACKAGE...")
		}
		return FeedWith(*out, rest, t, FeedOptions{Newest: *newest})
	case "stamp":
		t, err := loadTargetsOpt(*targets)
		if err != nil {
			return err
		}
		if len(rest) != 1 || t == nil || *forTargets == "" {
			return fmt.Errorf("usage: breadpkg stamp -targets FILE -for a,b [-o OUT] FILE.ipk")
		}
		return Stamp(rest[0], *out, strings.Split(*forTargets, ","), *policy, t)
	case "targets":
		t, data, err := ResolveTargets(*targets)
		if err != nil {
			return err
		}
		if *asJSON {
			_, err = os.Stdout.Write(data)
			return err
		}
		t.Describe(os.Stdout)
		return nil
	case "version":
		fmt.Println("breadpkg", version)
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	fmt.Fprint(os.Stderr, usage)
	return fmt.Errorf("unknown command %q", cmd)
}

// isTerminal reports whether f is an interactive terminal.
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
