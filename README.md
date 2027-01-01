# external-dns-sig0lease-webhook

An [external-dns](https://github.com/kubernetes-sigs/external-dns) webhook
provider that publishes Kubernetes hostnames as DNS leases
([RFC 9664](https://datatracker.ietf.org/doc/rfc9664/)), signed with SIG(0),
through a [sig0lease](https://github.com/NetworkCommons/sig0lease) proxy. It
works with any authoritative DNS server that accepts SIG(0)-signed dynamic
updates, such as BIND, without a vendor API.

**Status:** the provider works. The image and the Helm chart are not written
yet.

## How it works

Each name directly below a zone gets its own SIG(0) key, and holds everything
below it: with the zone `example.org`, the key of `app.example.org` also holds
`x.app.example.org`. A name is registered with a lease and refreshed at 80% of
it. If the webhook goes away for good, its records disappear when their leases
end.

- **Keys** are derived from one seed, so the seed is the only secret to store.
- **Restarts** lose nothing: leases outlast them, and external-dns sends every
  record again.
- **Another key's names** are refused by the proxy. Other names still go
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
- **TTLs** are set by the proxy.

## Configuration

Create a seed and keep it in a Secret, mounted as a file:

```sh
external-dns-sig0lease-webhook keygen > seed
```

**Back the seed up.** With another seed the webhook cannot change its names
until their key leases end, a week by default.

| Variable | Default | |
|---|---|---|
| `SIG0LEASE_SERVER` | required | The proxy's `host:port`, or its URL with `doh` |
| `SIG0LEASE_ZONES` | required | Zones to publish in, separated by commas |
| `SIG0LEASE_SEED_FILE` | required | File with the seed |
| `SIG0LEASE_TRANSPORT` | `tcp` | `tcp`, `tls`, `udp` or `doh`. With `tls` and `doh` the proxy's certificate is not checked |
| `SIG0LEASE_LEASE` | `1h` | Lease to ask for; the proxy may grant less |
| `SIG0LEASE_KEY_LEASE` | `168h` | How long a name stays reserved for its key |
| `SIG0LEASE_RESOLVER` | the system's | `host:port` of the DNS server that looks up CNAME targets |
| `SIG0LEASE_TIMEOUT` | `20s` | Time limit of one request to the proxy |
| `SIG0LEASE_WORKERS` | `4` | Names updated at once |
| `SERVER_HOST`, `SERVER_PORT` | `localhost`, `8888` | The webhook API |
| `HEALTH_SERVER_ADDR` | `:8080` | `/healthz`, `/readyz` and `/metrics` |
| `READINESS_CACHE_TTL` | `30s` | How long a readiness result is reused |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `LOG_FORMAT` | `json` | `json` or `text` |

The webhook API has no authentication. Run the webhook in external-dns's pod
and leave `SERVER_HOST` at `localhost`.

### external-dns

- Use `--registry=noop`. The key already proves who owns a name. With the TXT
  registry, set `--txt-prefix=_edns-%{record_type}.` so that its records stay
  below the name they describe and share its key.
- external-dns manages only A, AAAA and CNAME unless told otherwise:
  `--managed-record-types`.

### sig0lease

- Give the proxy a file-backed lease store on a persistent volume. If it
  forgets its leases, it refuses to register records that are still in DNS.
- Let it answer queries for its zones (`processing_rules` for opcode 0).
  Without that, records from before a restart stay until their lease ends when
  a hostname has changed meanwhile.

## Development

The toolchain is pinned with [devbox](https://www.jetify.com/devbox). With
direnv, run `direnv allow` once. Otherwise prefix commands with
`devbox run --`.

```sh
task check      # lint and unit tests
task test:e2e   # the webhook against BIND and a sig0lease proxy
task dev        # BIND and a sig0lease proxy on 127.0.0.1, until Ctrl-C
task dev:smoke  # check what the webhook relies on in that stack
```

`task dev` serves the zone `dev.test.`: BIND on port 5300 and the proxy on
8053 (`DEV_BIND_PORT` and `DEV_PROXY_PORT` change them). Its files, logs and
generated keys are in `.dev/`, which is recreated on every start.

## License

AGPL-3.0-or-later, because it uses sig0lease's client library. See
[LICENSE](LICENSE).
