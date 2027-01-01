// Command external-dns-sig0lease-webhook is an external-dns webhook provider
// that publishes DNS records as SIG(0)-signed leases (RFC 9664) through a
// sig0lease proxy.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
)

const name = "external-dns-sig0lease-webhook"

// version is set at build time with -ldflags "-X main.version=X.Y.Z".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is main without the process exit: it returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		_, _ = fmt.Fprintf(stdout, "%s %s\n", name, version)
		return 0
	}
	_, _ = fmt.Fprintln(stderr, "error: the provider is not implemented yet")
	return 1
}
