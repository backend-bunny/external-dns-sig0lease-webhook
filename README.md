# external-dns-sig0lease-webhook

An [external-dns](https://github.com/kubernetes-sigs/external-dns) webhook
provider that publishes Kubernetes hostnames as DNS leases
([RFC 9664](https://datatracker.ietf.org/doc/rfc9664/)), signed with SIG(0),
using [sig0lease](https://github.com/NetworkCommons/sig0lease). It works with
any authoritative DNS server that accepts SIG(0)-signed dynamic updates, such
as BIND, without a vendor API.

**Status:** complete, but nothing is released yet.

To install it with external-dns, use the
[Helm chart](charts/external-dns-sig0lease/README.md).

## How it works

Each name directly below a zone gets its own SIG(0) key, and holds everything
below it: with the zone `example.org`, the key of `app.example.org` also holds
`x.app.example.org`. A name is registered with a lease and refreshed at 80% of
it.

There are two ways to run it:

- **Embedded (default):** the webhook runs sig0lease itself and updates the DNS
  server directly. It needs a key that may update the whole zone, and keeps its
  leases in a Secret.
- **External proxy:** the webhook sends its updates to a sig0lease proxy that
  runs elsewhere, and only ever holds the keys of its own names. Choose this to
  share a zone between clusters that should not be able to change each other's
  names, or to have records disappear when the cluster does: leases end only
  while sig0lease runs.

- **Keys** are derived from one seed, so the seed is the only secret to store.
- **Restarts** lose nothing: leases outlast them, and external-dns sends every
  record again.
- **Another key's names** are refused by sig0lease. Other names still go
  through, and external-dns retries on its next sync.

### Limits

- **CNAMEs directly below a zone are published as addresses.** DNS servers keep
  no CNAME next to the name's key, so the webhook looks up the target and
  publishes its A and AAAA records. It looks again at every lease refresh, 48
  minutes apart by default; set a shorter `SIG0LEASE_LEASE` for targets that
  change often. Deeper CNAMEs, such as `x.app.example.org`, stay CNAMEs.
- **Not published:** records at a zone's own name, and wildcards directly below
  a zone (`*.example.org`). `*.app.example.org` works.
- **Record types:** A, AAAA, CNAME, TXT, SRV and MX.
- **TTLs** are the same for all records: `SIG0LEASE_TTL`, or what the external
  proxy sets.

## Configuration

The Helm chart sets up everything here except the zones and the DNS server.

Create a seed and keep it in a Secret, mounted as a file:

```sh
external-dns-sig0lease-webhook keygen > seed
```

**Back the seed up.** With another seed the webhook cannot change its names
until their key leases end, a week by default.

Settings are environment variables. `NAME=value` arguments give defaults for
those that are not set.

| Variable | Default | |
|---|---|---|
| `SIG0LEASE_ZONES` | required | Zones to publish in, separated by commas |
| `SIG0LEASE_SEED_FILE` | required | File with the seed |
| `SIG0LEASE_LEASE` | `1h` | How long records last without a refresh; an external proxy may grant less |
| `SIG0LEASE_KEY_LEASE` | `168h` | How long a name stays reserved for its key |
| `SIG0LEASE_RESOLVER` | the system's | `host:port` of the DNS server that looks up CNAME targets |
| `SIG0LEASE_WORKERS` | `4` | Names updated at once |
| `SERVER_HOST`, `SERVER_PORT` | `localhost`, `8888` | The webhook API |
| `HEALTH_SERVER_ADDR` | `:8080` | `/healthz`, `/readyz` and `/metrics` |
| `READINESS_CACHE_TTL` | `30s` | How long a readiness result is reused |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `LOG_FORMAT` | `json` | `json` or `text` |

For the embedded mode:

| Variable | Default | |
|---|---|---|
| `SIG0LEASE_UPSTREAM` | required | `host:port` of the DNS server to update |
| `SIG0LEASE_ZONE_KEYS_DIR` | required | Directory with each zone's key pair, as a `.key` and a `.private` file of any name |
| `SIG0LEASE_STORE_SECRET` | none | Name of an existing Secret in the pod's namespace that keeps the leases |
| `SIG0LEASE_TTL` | `5m` | TTL of every record |

For an external proxy:

| Variable | Default | |
|---|---|---|
| `SIG0LEASE_SERVER` | required | The proxy's `host:port`, or its URL with `doh` |
| `SIG0LEASE_TRANSPORT` | `tcp` | `tcp`, `tls`, `udp` or `doh`. With `tls` and `doh` the proxy's certificate is not checked |
| `SIG0LEASE_TIMEOUT` | `20s` | Time limit of one request |

The webhook API has no authentication. Run the webhook in external-dns's pod
and leave `SERVER_HOST` at `localhost`.

### external-dns

- Use `--registry=noop`. The key already proves who owns a name. With the TXT
  registry, set `--txt-prefix=_edns-%{record_type}.` so that its records stay
  below the name they describe and share its key.
- external-dns manages only A, AAAA and CNAME unless told otherwise:
  `--managed-record-types`.

### Embedded mode

Create a zone key and let it update the zone. With BIND:

```sh
dnssec-keygen -a ED25519 -T KEY -n HOST example.org
```

Add the `KEY` record from the `.key` file to the zone, and grant it the zone in
`named.conf`:

```
zone "example.org" {
    type primary;
    file "example.org.zone";
    update-policy { grant example.org. zonesub ANY; };
};
```

Put both files in a Secret and mount it at `SIG0LEASE_ZONE_KEYS_DIR`. A
Secret's keys can't have the `+` of the file names, so rename them:

```sh
kubectl create secret generic zone-key \
  --from-file=example.org.key=Kexample.org.+015+12345.key \
  --from-file=example.org.private=Kexample.org.+015+12345.private
```

- **Lease Secret:** create an empty Secret and allow the pod's service account
  to `get` and `patch` it, with `resourceNames` limited to that Secret. It
  holds no keys. Leases that were not saved are recovered from DNS, but
  without a Secret, hostnames removed while the webhook is down stay in DNS.
- **Temporary directory:** the webhook needs a writable one at startup, `/tmp`
  or `TMPDIR`.
- **Run one replica.** Two would overwrite each other's saved leases.

### External sig0lease proxy

- Give the proxy a file-backed lease store on a persistent volume. If it
  forgets its leases, it refuses to register records that are still in DNS.
- Let it answer queries for its zones (`processing_rules` for opcode 0).
  Without that, records from before a restart stay until their lease ends when
  a hostname has changed meanwhile.

## Image

`ghcr.io/backend-bunny/external-dns-sig0lease-webhook`, for `linux/amd64` and
`linux/arm64`, tagged with the version. It holds one static binary and CA
certificates, without a shell, and runs as uid 65532. It works with a read-only
root filesystem if `/tmp` is writable. Each release is signed with cosign; its
notes have the digest and the command to verify it.

The license files of everything in the binary are in
`/usr/share/licenses/external-dns-sig0lease-webhook`.

## Development

The toolchain is pinned with [devbox](https://www.jetify.com/devbox). With
direnv, run `direnv allow` once. Otherwise prefix commands with
`devbox run --`.

```sh
task check      # lint and unit tests
task test:e2e   # the webhook against BIND and a sig0lease proxy
task dev        # BIND and a sig0lease proxy on 127.0.0.1, until Ctrl-C
task dev:smoke  # check what the webhook relies on in that stack
task image      # build the image for this machine with melange and apko
task image:test # run it in Docker against that stack
task chart      # check the Helm chart
task chart:e2e  # install the chart and the image in a throwaway kind cluster
```

`task dev` serves the zone `dev.test.`: BIND on port 5300 and the proxy on
8053 (`DEV_BIND_PORT` and `DEV_PROXY_PORT` change them). Its files, logs and
generated keys are in `.dev/`, which is recreated on every start.

## License

AGPL-3.0-or-later, because it uses sig0lease's client library. See
[LICENSE](LICENSE).
