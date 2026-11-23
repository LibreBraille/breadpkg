# breadpkg

breadpkg builds packages for Bread OS readers. You describe a package in a short YAML file, run one command, and get an .ipk that installs with opkg.

## Install

You need Go 1.24 or later. Dependencies are vendored, so this works offline.

```
go build -o breadpkg ./src
```

## Build your first package

breadpkg already knows the readers and firmware you can build for. To see the list, run `breadpkg targets`.

Create a package:

```
breadpkg new hello
```

breadpkg asks what you're packaging, then a few questions with defaults: name, version, description, maintainer, license, and which readers it's for. When it's done, you have a package.yaml you can read and edit. The questions are only a way to write that file.

Build it:

```
breadpkg build hello
```

breadpkg prints what's in the package, what it needs, and which readers it works on. The package is in hello/dist. Copy it to the reader and install it with opkg.

## Package something you already built

Run breadpkg new inside a directory that already has files. breadpkg looks for ARM programs, scripts, boot hooks (files named like S80name), a menu registry file, a license, and a build script, and offers to package what it finds:

```
cd my-app
breadpkg new
```

```
Found in /home/me/my-app:
  program    hello                    ARM program that uses the reader's own libraries
  boot hook  S80hello                 boot hook, started when the reader boots
  license    LICENSE                  MIT
Package what I found?  [Y/n]:
```

If you say yes, the recipe already has the install steps, the right abi, and your license. A directory laid out like the reader, with opt or etc folders, is packaged as it is. If breadpkg spots a problem, such as a program that needs a newer glibc than the reader has, it tells you before you build.

Other ways to start:

| Command | What it does |
| --- | --- |
| breadpkg new -type app | Skips the type question. The types are script, app, boot-hook and speech-engine. |
| breadpkg new -url https://.../tool-1.2.tar.gz | Downloads a source tarball and fills in its name, version and sha256. |
| breadpkg new -yes | Accepts every default and asks nothing. It does this by itself when there's no terminal. |

## Commands

For building packages:

| Command | What it does |
| --- | --- |
| new [NAME] | Creates a package, or sets one up around files you already have. |
| build [DIR] | Builds the recipe in DIR (default: the current directory). Use -v to list every file. |
| checksum [DIR] | Fills in the sha256 of each source in package.yaml. |
| lint FILE.ipk | Checks a package. Works on packages built elsewhere. |
| targets | Lists the readers and firmware breadpkg knows about. |

For publishing, which most package authors never need. See [Publishing a feed](docs/publishing.md):

| Command | What it does |
| --- | --- |
| feed PACKAGE... | Builds one feed per target from packages that name their targets. |
| index FEEDDIR | Writes Packages and Packages.gz for a flat directory of packages. |
| stamp FILE.ipk | Adds the target check to a package built elsewhere. |

Run breadpkg with no arguments to see every option.

## Learn more

- [Recipe reference](docs/recipe.md)
- [Targets and policy](docs/targets.md)
- [Publishing a feed](docs/publishing.md)

To run the tests, use `go test ./...`.
