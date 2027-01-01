# external-dns-sig0lease

Installs [external-dns](https://github.com/kubernetes-sigs/external-dns) with
its official chart, and with
[external-dns-sig0lease-webhook](https://github.com/backend-bunny/external-dns-sig0lease-webhook)
as its DNS provider. Records are published as SIG(0)-signed DNS leases, in any
DNS server that accepts SIG(0)-signed updates, such as BIND.

## Install

1. Give the webhook a key that may update the zone. The webhook's README shows
   how with BIND. Then create the two Secrets, with these names:

   ```sh
   kubectl create namespace dns

   docker run --rm ghcr.io/backend-bunny/external-dns-sig0lease-webhook:0.1.0 keygen > seed # x-release-please-version
   kubectl -n dns create secret generic external-dns-sig0lease-seed --from-file=seed

   kubectl -n dns create secret generic external-dns-sig0lease-zone-keys \
     --from-file=example.org.key=Kexample.org.+015+12345.key \
     --from-file=example.org.private=Kexample.org.+015+12345.private
   ```

   Back the seed up. With another one, names stay locked until their key leases
   end, a week by default.

2. Write `values.yaml`:

   ```yaml
   external-dns:
     provider:
       webhook:
         env:
           - name: SIG0LEASE_ZONES
             value: example.org
           - name: SIG0LEASE_UPSTREAM
             value: 192.0.2.53:53 # the DNS server to update
   ```

3. Install it:

   ```sh
   helm install dns oci://ghcr.io/backend-bunny/charts/external-dns-sig0lease \
     --version 0.1.0 --namespace dns --values values.yaml # x-release-please-version
   ```

A Service or Ingress with a hostname in the zone is now published. For a
Service, set the annotation `external-dns.kubernetes.io/hostname`.

## Values

Everything is under `external-dns` and goes to the
[official chart](https://github.com/kubernetes-sigs/external-dns/tree/master/charts/external-dns),
such as `sources`, `policy` or `serviceMonitor`.

- **The webhook's settings** go in `external-dns.provider.webhook.env`. Its
  README lists them all.
- **Lists replace, they don't add.** If you set `extraVolumes`, or the
  webhook's `args` or `extraVolumeMounts`, repeat this chart's entries from
  `values.yaml`.
- **Records are removed** with their Service or Ingress (`policy: sync`). Only
  names that the webhook registered are ever touched.

To use a sig0lease proxy that runs elsewhere, set `SIG0LEASE_SERVER` instead of
`SIG0LEASE_UPSTREAM`. The zone key Secret is not needed then.

## Lease Secret

With `SIG0LEASE_UPSTREAM` the webhook keeps its leases in the Secret
`external-dns-sig0lease-leases`, and may read and change no other. It holds
public records and public keys only. Uninstalling the chart keeps the Secret
and the records in DNS.

The names of the Secrets are fixed, so install the chart once per namespace.
