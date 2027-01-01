# external-dns-sig0lease-webhook

An [external-dns](https://github.com/kubernetes-sigs/external-dns) webhook
provider that publishes Kubernetes hostnames as DNS leases
([RFC 9664](https://datatracker.ietf.org/doc/rfc9664/)), signed with SIG(0),
through a [sig0lease](https://github.com/NetworkCommons/sig0lease) proxy. It
works with any authoritative DNS server that accepts SIG(0)-signed dynamic
updates, such as BIND, without a vendor API.

**Status:** the development environment is in place. The provider, the image
and the Helm chart are not written yet.

## Development

The toolchain is pinned with [devbox](https://www.jetify.com/devbox). With
direnv, run `direnv allow` once. Otherwise prefix commands with
`devbox run --`.

```sh
task check      # everything CI checks, except the smoke test
task dev        # BIND and a sig0lease proxy on 127.0.0.1, until Ctrl-C
task dev:smoke  # register names through that stack, then stop it
```

`task dev` serves the zone `dev.test.`: BIND on port 5300 and the proxy on
8053 (`DEV_BIND_PORT` and `DEV_PROXY_PORT` change them). Its files, logs and
generated keys are in `.dev/`, which is recreated on every start.

## License

AGPL-3.0-or-later, because it uses sig0lease's client library. See
[LICENSE](LICENSE).
