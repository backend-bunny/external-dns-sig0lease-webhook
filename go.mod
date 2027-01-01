module github.com/backend-bunny/external-dns-sig0lease-webhook

go 1.27.3

tool (
	github.com/NetworkCommons/sig0lease/cmd/sig0lease
	github.com/NetworkCommons/sig0lease/cmd/sig0lease-client
)

require (
	codeberg.org/miekg/dns v0.6.82 // indirect
	github.com/NetworkCommons/sig0lease v0.0.0-20261226223851-b2639e500cf4 // indirect
	golang.org/x/crypto v0.53.0 // indirect
	golang.org/x/net v0.56.0 // indirect
	golang.org/x/sync v0.19.0 // indirect
	golang.org/x/sys v0.46.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)
