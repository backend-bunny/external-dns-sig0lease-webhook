# Agent Guide — external-dns-sig0lease-webhook

An external-dns webhook provider that publishes records as SIG(0)-signed DNS
leases (RFC 9664). It runs sig0lease inside itself (embedded mode) or talks to
a sig0lease proxy. Read `README.md` for the modes and the local setup.

## Status

Development environment, provider, packaging and Helm chart are done. Nothing
is released yet.

## Hard rules

- **License: AGPL-3.0-or-later**, because the binary links sig0lease's client.
- **Library, not fork.** Use sig0lease's public Go packages. Don't copy or
  patch its code here.
- **One sig0lease version.** `go.mod` pins the client library and, through its
  `tool` lines, the proxy the tests run.
- **No CNAME at a key's own name.** BIND drops a CNAME next to a KEY but
  answers NOERROR, and the proxy reports success (`hack/dev-smoke.sh` checks
  this). Never send one there. CNAMEs below the key's name are fine.
- **Both modes share one path.** The embedded proxy gets the same signed
  updates as an external one; only the transport differs. Keep mode-specific
  code in `internal/embedded`.
- **Recover only our own names.** A lease is rebuilt from DNS only when the KEY
  there is the one derived from our seed.
- **Key derivation is frozen.** Changing `internal/keys` changes every key and
  locks deployments out of their names until the key leases end.
- **Don't import external-dns's `plan`, `provider` or webhook packages** outside
  tests: they link the Kubernetes client. `endpoint` is fine. Tests use them to
  check the contract.
- **One failing name never blocks the others**, and a failed lookup never takes
  down records that work.
- **Shutdown doesn't deregister.** Names stay up while the webhook restarts.
- **Never log or commit key material**: seeds, private keys, `.private` files.
  Development keys are generated into `.dev/` on every start.
- **Pin everything.** Actions by full SHA with a version comment, tools in
  `devbox.json` + `devbox.lock`, modules in `go.sum`. Generate lock files with
  their tool, never by hand.
- **CI and Taskfile call the same `hack/` scripts.** Logic goes in the script,
  not in the workflow or the Taskfile.
- **Conventional Commits.** PR titles and commit subjects are
  `type(scope)!: subject`; CI enforces it because they set the version.
- **Never push to `main` directly.** Branch, PR, `ci-ok` green.
- **No Dockerfiles.** Images are built with melange and apko only, from Wolfi
  packages. The build is offline: `hack/build.sh` vendors the modules first.
- **melange keys are thrown away** after each build. Images are signed with
  keyless cosign.
- **`apko.lock.json` changes only with `task image:lock`**, and in the same PR
  as any change to `apko.yaml`.
- **Licenses travel with the binary.** `hack/notices.py` fails on a module
  without a license file.
- **The chart leaves `env` to the user.** Its own settings for the webhook go in
  `args`, as `NAME=value` defaults: Helm replaces lists, so presets in `env`
  would disappear when a user sets theirs.
- **The lease Secret has no `data` in the chart**, or an upgrade would wipe it.
- **Chart renders are reviewed.** A change to what it renders updates the
  golden files (`task chart:golden`) in the same PR.
- **Releases come from release-please.** Never change versions or push release
  tags by hand.
- **This repo is public.** Don't name private clusters, hosts or domains. Use
  `example.org` names and documentation address ranges.

## Layout

```
cmd/external-dns-sig0lease-webhook/  # the binary: serve, keygen
internal/
  config/                            # environment variables
  names/                             # hostname -> the name whose key holds it
  keys/                              # seed -> SIG(0) key of a name
  records/                           # external-dns endpoint -> DNS records
  resolve/                           # addresses of CNAME targets
  lease/                             # registers and refreshes names
  embedded/                          # sig0lease in the process, its store and recovery
  kube/                              # the one Secret that keeps the leases
  provider/, server/                 # external-dns's operations, and their HTTP API
  metrics/
test/e2e/                            # the binary against the local stack
hack/                                # scripts shared by CI and the Taskfile
  build.sh, test.sh, publish.sh      # the image; lock.sh updates its Wolfi packages
  chart-test.sh, chart-publish.sh    # the chart; chart-e2e.sh installs it in kind
  dev-stack.sh                       # BIND + sig0lease on 127.0.0.1; runs a command against them
  e2e.sh                             # runs test/e2e
  dev-smoke.sh                       # what the webhook relies on, checked against that stack
.github/                             # CI and the setup-tools action
charts/external-dns-sig0lease/       # wraps the official external-dns chart
melange.yaml, apko.yaml              # the package and the image
devbox.json, devbox.lock             # pinned toolchain
renovate.json                        # dependency updates
```
