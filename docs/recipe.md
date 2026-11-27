# Recipe reference

A recipe is a file named package.yaml. Each package lives in its own directory, next to the files it installs.

```yaml
package:
  name: braille-shell
  version: "0.2-2"
  arch: armv7-3.2
  abi: firmware
  description: Terminal on the braille display.
  section: utils
  maintainer: Your Name <you@example.com>
  license: MIT
  reboot-required: true
  depends:
    - bread-app-runtime >= 0.3-4
  targets: [braille-reader-2.6.0, nls-ereader-3.0.1, nls-ereader-3.1.0]

pipeline:
  - runs: sh build.sh
  - uses: install
    with: {from: dist/braille-shell, to: /opt/lib/braille-shell/braille-shell, mode: "0755"}
  - uses: menu
    with:
      app_id: org.librebraille.BrailleShell
      id: 1004
      name: braille shell
      exec: /opt/bin/bread-app-run /opt/lib/braille-shell/braille-shell --daemon
      service: braille_shell
      entry: false
```

breadpkg rejects fields it doesn't know, so a typo is an error, not a silent no-op.

## Package

| Field | Notes |
| --- | --- |
| name | Lowercase letters, digits, and + _ . - |
| version | A quoted string, such as "1.1-4". The part after the dash is the package release. |
| arch | armv7-3.2 or all. |
| abi | firmware, entware, or omitted. See below. |
| description | One line. |
| section | Optional. For example utils or sound. |
| maintainer | Name and email. |
| license | An SPDX identifier, such as MIT. |
| url | Optional. The project's home page. |
| reboot-required | true adds Reboot-Required: yes, and makes postinst and prerm flag that a reboot is needed. See [Scripts](#scripts). |
| conffiles | Optional. A list of absolute paths, such as /opt/etc/hello.conf, that the package installs and the user may edit. opkg keeps a user's changes on upgrade instead of overwriting them. Each must be a regular file in the package. |
| depends | A list like "bread-app-runtime >= 0.3-4". Operators are <<, <=, =, >= and >>. |
| suggests | Optional. A list written like depends. opkg shows them but doesn't install them. |
| provides, replaces, conflicts | Optional. Lists of package names, for the control fields of the same name. A package can't name itself. Conflicts can carry a version, written like depends. Provides and replaces take names only, because opkg ignores a version there: a package that replaces nls-speech replaces every version of it. |
| source | Optional. An https URL for the package's corresponding source, written to the Source field. Use it when the package ships GPL or LGPL code. |
| targets | Required. The firmware the package supports, from the target list. Run breadpkg targets to see them. The package refuses to install on any other firmware. |
| policy | Optional. Use it when the package only works on certain hardware, such as nls or mantis. breadpkg then rejects a target that is wider. See [Targets or policy?](targets.md#targets-or-policy). |

The abi field says which glibc your programs use:

- firmware: the program runs on the reader's own glibc, version 2.26 or older. Don't list libc in depends.
- entware: the program runs with Entware's libraries, glibc 2.27 or older. List libc in depends.

## Sources

Sources are optional. breadpkg downloads each one, checks its hash, and unpacks it into $srcdir.

```yaml
sources:
  - url: https://github.com/jpwhiting/svox-pico/archive/422a3bb.tar.gz
    sha256: ""
```

Archives unpack as they are, so a GitHub archive lands in a directory such as svox-pico-422a3bb.... Add strip: 1 to drop that top directory, like tar --strip-components, so $srcdir holds the project's files directly:

```yaml
sources:
  - url: https://github.com/jpwhiting/svox-pico/archive/422a3bb69d5f49f9f791b73d72ea7d8aff78d150.tar.gz
    sha256: ""
    strip: 1
```

With more than one source, add dir to unpack each into its own directory under $srcdir, such as dir: svox-pico. A url can also be file:///path, which is how you build against a tarball you haven't published yet.

Pin a commit or a release, and treat the hash as the pin. A tag alone can be moved.

Run breadpkg checksum to fill in the hashes. The first time you build, breadpkg caches each download by hash, so later builds work offline.

## Pipeline

The pipeline is a list of steps, run in order.

### runs

Runs a shell command in the recipe directory with sh -e.

```yaml
- runs: make DESTDIR=$pkgdir/opt/lib/hello install
```

Your command can use these variables: $srcdir for unpacked sources, $pkgdir for the files that go in the package, and $workdir for the recipe directory. breadpkg clears the rest of the environment, except PATH and HOME, so builds don't depend on your shell. It sets SOURCE_DATE_EPOCH, TZ=UTC and LC_ALL=C.

### install

Copies a file or a directory into the package.

| Field | Notes |
| --- | --- |
| from | A path in the recipe directory, or one that starts with $srcdir. |
| to | An absolute path on the reader. It can be anywhere, such as /etc/init.d for a boot hook. |
| mode | An octal string, such as "0755". Defaults to 0644, or 0755 for executable files. |

Symlinks inside a directory you install stay symlinks.

### symlink

Adds a symlink to the package.

```yaml
- uses: symlink
  with: {path: /opt/bin/hello, target: ../lib/hello/hello}
```

The target can be relative or absolute. A link your runs command creates in $pkgdir works too.

### checksums

Writes a SHA256SUMS file that lists every regular file in the package, for packages that verify themselves. Put it after the steps that add files.

```yaml
- uses: checksums
  with: {paths: relative}
```

| Field | Notes |
| --- | --- |
| paths | Required. Use relative for opt/bin/hello, or absolute for /opt/bin/hello. Pick the form your own verifier expects. |
| to | Optional. Defaults to /opt/lib/NAME/SHA256SUMS. |

### menu

Registers the app with the reader's menu. breadpkg writes the registry file in /opt/etc/bread-menu/apps.d, adds the scripts that run bread-menu sync on install and remove, and adds a dependency on bread-menuext (>= 0.3-1). When exec starts with /opt/bin/bread-app-run, it also adds bread-app-runtime (>= 0.3-4), which opens the activity the reader assigns. If depends already lists either package at a lower version, the build stops and says which to raise. The fields are checked against the rules bread-menu applies on the reader, so a recipe that builds registers.

| Field | Notes |
| --- | --- |
| app_id | Required. The app's name in the menu and its activity configuration. Use a reverse-DNS name of your own, such as org.yourname.notes: up to 96 letters, digits and . _ -. It can't start with com.humanware., and org.example. is refused as a placeholder. |
| id | Optional, and best left out: the reader then picks a free activity number and keeps it. If you set one, use 100 to 65535. 1000 to 1999 belong to Cellshock's system apps. |
| name | The label: up to 64 letters, digits, spaces and . _ + ( ) -. |
| exec | The command that starts the app: an absolute path and its arguments, up to 400 characters of letters, digits, spaces and _ . / = : + , @ % -. It isn't run through a shell, so there's no quoting. |
| service | The app's D-Bus service name without com.humanware.app.: a lowercase letter, then up to 47 lowercase letters, digits and _. bread-menu creates the D-Bus policy for com.humanware.app.SERVICE from it. |
| entry | Set to false for an app that another app opens. It gets a D-Bus policy but no menu row. Defaults to true. |
| extensions | Optional. The file types the app opens from the file manager, each with its dot, such as [.txt, .brf]: up to 32, each up to 15 letters, digits and _ + - after the dot. They're written in lowercase. |
| extensions_mode | Optional, with extensions. For a type a stock app already opens, fallback (the default) leaves it to the stock app, and override takes it. |
| file | The registry file name. Defaults to NAME.conf. |

### boot

Starts the app the menu step registers, and stops it. Put it after the menu step. It writes an Entware boot hook, /opt/etc/init.d/SNNNAME, and adds its restart to postinst and its stop to prerm: removing the package stops the app and waits up to five seconds for it to exit first, and an upgrade stops the running copy so the new one replaces it. With start: boot, the upgrade then starts the new copy. With start: menu, it starts it only if the old copy was running and the app has a menu entry; otherwise the app starts again when it is next chosen in the menu, or opened by another app. With no fields (or no with at all), the app starts at boot.

| Field | Notes |
| --- | --- |
| start | boot (the default) starts the app at boot, through the launcher bread-menu writes for its menu entry, so it needs one. menu leaves starting it to the reader: Baker starts it when it is first chosen in the menu, and it keeps running from then on, as the stock apps do. |
| program | The app's own program, which the package must install in an earlier step. Defaults to the first absolute path in the menu step's exec other than /opt/bin/bread-app-run. A compiled program is stopped by its executable. A script is stopped by being the first argument, other than options, that its interpreter was given, so for an exec like /opt/bin/bread-app-run /opt/bin/python3 /opt/lib/app/app.py, set program to /opt/lib/app/app.py: the default would be the interpreter, which isn't the package's, and the build fails rather than stop every python3 process. |
| order | The hook's two-digit start order. Defaults to 81. |

bread-menu's launcher tells the app its activity number, D-Bus name and name in BREAD_ACTIVITY, BREAD_SERVICE and BREAD_APP_NAME (the last two from bread-menuext 0.3-2), so a Bread app opened with activity 0 and no name or service (bread-app-runtime 0.3-5) is whatever its registry file says.

### speech-provider

Registers a speech engine for Settings. Your package must install exactly one manifest, at /opt/share/bread-speech/synthesizers/ID.conf or /opt/share/nls-speech/synthesizers/ID.conf.

```yaml
- uses: speech-provider
  with: {id: pico, name: SVOX Pico}
```

The package depends on bread-speech-runtime (>= 0.6-3) and suggests enhanced-speech-settings. breadpkg also adds the scripts that refresh the voice list. No package is called bread-speech-runtime. It's a name that nls-speech provides on the NLS eReader and bread-native-speech provides on Braille Reader firmware, so opkg installs whichever one the reader's feed has. Add a checksums step if the engine verifies its files.

### target-selector

Installs a script after filling in two placeholders: @TARGETS@ becomes the table of targets and their firmware patterns, and @MODELS@ becomes the table of model names. Both come from the target list, in its order. The bread-feeds package uses this for bread-target.

```yaml
- uses: target-selector
  with: {from: files/bread-target, to: /opt/bin/bread-target}
```

## Scripts

To run your own commands at install time, put preinst, postinst, prerm or postrm files next to package.yaml. In postinst, prerm and postrm, write only the commands. breadpkg adds the shebang and wraps them:

- Every script does nothing when the package is installed into an offline root.
- preinst checks the firmware against targets first, then runs yours. Yours must start with #!/bin/sh.
- postinst runs the steps' commands, such as the menu sync, then yours.
- prerm does nothing on upgrade. Otherwise it runs yours, then the steps' cleanup.
- postrm runs the steps' commands, then yours.

With reboot-required: true, postinst and prerm end by touching /run/reboot-required, adding the package name to /run/reboot-required.pkgs, and printing a REBOOT REQUIRED line. Don't write this yourself. prerm still skips it on upgrade, because the new version's postinst marks the reboot. If your script exits early, for example with exit 0 when a check fails, the reboot isn't marked.

A checksums step lists every regular file, conffiles included. If your package verifies itself, skip conffiles in the verifier, or a user's edit will look like a changed file.

## Test

Test steps run after the build, on your machine, with $pkgdir set. They can't run ARM programs.

```yaml
test:
  - runs: python3 test_provider.py
```

## Subpackages

One recipe can produce more than one package. Each subpackage has its own pipeline, its own conffiles and its own scripts, named NAME.postinst and so on. It inherits everything else from the main package, except reboot-required.

```yaml
subpackages:
  - name: hello-docs
    description: Documentation for hello.
    pipeline:
      - uses: install
        with: {from: docs, to: /opt/share/doc/hello}
```

## Output

breadpkg build writes NAME_VERSION_ARCH.ipk to dist, with a .build.json file that records the hash of every input. It then lints the package and deletes it if lint fails.

Lint checks that programs are ARM hard-float and fit the glibc limit, that the package has a license, and that its scripts are executable shell scripts. Packages can install anywhere on the reader.

Two optional checks need extra input. Add -feed with a Packages file to check that dependencies exist and the version is newer than the published one. Lint also checks the package against its policy and the retired names. See [Targets and policy](targets.md).
