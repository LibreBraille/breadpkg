# Publishing a feed

You only need this page to host packages for readers. To build a package, see the [README](../README.md) and the [recipe reference](recipe.md).

## How readers find packages

A reader's opkg gets packages from feeds: web directories that hold .ipk files and a Packages index. On the reader, bread-target checks the hardware model and firmware version, matches them against the targets, and adds one feed for each match:

```
src/gz bread-all                https://example.com/all
src/gz bread-nls-ereader-3.1.0  https://example.com/nls-ereader-3.1.0
```

So you publish one directory per target under a base URL. The all feed is the bootstrap. It holds the bread-feeds package, which provides bread-target.

## Build the feeds

breadpkg feed reads each package's Bread-Targets field and copies the package into a directory for every target it lists.

```
breadpkg feed -o feeds dist
```

```
feeds/
  all/                   feeds_1.2-2_all.ipk, Packages, Packages.gz
  nls-ereader-3.1.0/     braille-shell_0.2-2_armv7-3.2.ipk, Packages, Packages.gz
  braille-reader-2.6.0/  braille-shell_0.2-2_armv7-3.2.ipk, Packages, Packages.gz
  index.json
```

Upload the feeds directory so that each target is at BASE/TARGET.

- Every target gets a directory, even an empty one.
- A package that names several targets is copied into each.
- A feed holds one version of each package name.
- To build from a pool that holds several versions of a package, add -newest. feed then keeps the highest version of each name, compared by dpkg's rules, and ignores the older ones. Two files with the same version are still an error.
- feed checks the policy and retired names.
- index.json lists each target and its packages. Nothing on the reader uses it.
- Running the command again replaces the output directory, but only if breadpkg made it.

## A package without targets

Packages built with breadpkg already name their targets. For a package built elsewhere, add them first:

```
breadpkg stamp -for nls-ereader-3.1.0 -policy nls package.ipk
```

stamp adds the check that refuses to install on other firmware, a Bread-Targets field, and optionally a Bread-Policy field. It keeps the rest of the package as it is.

## A single flat feed

breadpkg index writes Packages and Packages.gz for every .ipk in one directory. It knows nothing about targets, so it suits a local test feed, not the published layout.

```
breadpkg index my-feed
```
