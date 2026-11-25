# Targets and policy

A package says which firmware it supports in its own package.yaml, by listing targets:

```yaml
package:
  targets: [braille-reader-2.6.0, nls-ereader-3.1.0]
```

The targets are names from a list of known readers and firmware. That list is targets.json, and a copy ships inside breadpkg, so you don't need to fetch anything. Run `breadpkg targets` to see it.

To use a different list, such as a newer one or one for testing, pass it with -targets or set BREADPKG_TARGETS. To start your own, run `breadpkg targets -json > my-targets.json`.

## Targets or policy?

Every package needs targets. A policy is optional.

| | Target | Policy |
| --- | --- | --- |
| It answers | Which firmware does this package install on? | Which hardware is this package allowed to claim? |
| Required | Yes, at least one | No |
| Set in | targets in package.yaml | policy in package.yaml |
| Effect | Readers refuse to install on other firmware, and the package goes into that firmware's feed | breadpkg refuses to build or publish a package whose targets are too wide |
| On the reader | Enforced at install | Recorded as a label only. It doesn't affect installing. |

A target is what the package does. A policy is a rule you set for yourself so the package can't claim more than it should.

## Targets

A target matches a reader by model, product and firmware version. Leave a field out to match anything.

Use targets to say which firmware you built and tested the package on. Pick every firmware you support, and no others. For a package that works on any reader running Braille Reader 2.6.0, list `braille-reader-2.6.0`. For one that also runs on the NLS eReader, add `nls-ereader-3.1.0` and `nls-ereader-3.0.1`. If you're not sure how a target is defined, run `breadpkg targets`.

```json
{
  "schema": 1,
  "platform": {
    "models": {"_NLSBR20": "NLS eReader"},
    "products": {"NLS_eReader": "NLS eReader firmware"}
  },
  "targets": {
    "nls-ereader-3.1.0": {
      "description": "NLS eReader running NLS eReader 3.1.0 build 4432",
      "models": ["_NLSBR20"],
      "products": ["NLS_eReader"],
      "versions": ["3.1.0_build4432"]
    }
  }
}
```

When you build a package, breadpkg adds a preinst check that refuses to install on any other firmware, and a Bread-Targets field to the control file.

## Policies

A policy is a named hardware profile in targets.json. A package opts in by naming one in its recipe, and breadpkg then rejects any target the package lists that is wider than the profile. breadpkg never looks at package names to decide one.

Use a policy when a package only makes sense on certain hardware, and you want a mistake to fail at build time. For example:
- A speech add-on that only works on NLS eReader hardware declares `policy: nls`. If someone later adds `braille-reader-2.6.0`, which matches every model, the build fails.
- An app that depends on the Mantis keyboard declares `policy: mantis`. The build fails if any of its targets could also match a Chameleon or a BI.

Skip the policy for packages that work on any reader. Policy only narrows what targets may list. It never adds a target, and it doesn't change what the reader installs.

```json
"policies": {
  "nls":       {"description": "NLS eReader hardware", "models": ["_NLSBR20"], "products": ["NLS_eReader"]},
  "mantis":    {"description": "APH Mantis Q40", "models": ["_APHQT40"]},
  "mantis-fw": {"description": "APH Mantis Q40 on one firmware build", "models": ["_APHQT40"], "versions": ["2.6.0_build5120"]}
}
```

A policy can limit models, products, versions, or any mix. A target is within a policy when, for each field the policy limits, the target lists values and they are all in the policy. A target that leaves a field out matches everything, so it is wider than any policy that limits that field. That is why a package under the mantis policy can't use braille-reader-2.6.0, which matches every model.

In the recipe, name the policy next to the targets:

```yaml
package:
  policy: mantis
  targets: [mantis-2.6.0]
```

breadpkg records the policy in a Bread-Policy field, so lint, stamp and feed can check packages built elsewhere. To tie a package to certain firmware, list versions in a policy and use targets with those versions.

The same file can retire package names:

```json
"retired": ["tts-openevv"]
```

A package can't use a retired name, or list one in Provides, Replaces or Conflicts.

breadpkg checks all of this when it builds, stamps or assembles a feed, and when you run lint. To publish packages, see [Publishing a feed](publishing.md).
