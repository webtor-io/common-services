# common-services
Collection of commonly used services at webtor.io

## Probe
Generates standard liveness and readiness probe endpoints for kubernetes

## Serve
Runs simultaneously multiple services in goroutines

## GracefulServer
Drains an `http.Server` on SIGTERM: stops accepting, waits for in-flight requests
up to `--shutdown-timeout` / `WEB_SHUTDOWN_TIMEOUT` (default 20s), then cuts what is
still open and waits up to 2s more for the handlers of the cut connections to
return. Closing only the listener lets the process exit mid-response, and the
ingress answers 502. Set `terminationGracePeriodSeconds` to at least the preStop
sleep + the timeout + 2s, plus whatever the rest of the shutdown needs.

Connections cut at the timeout are closed with a TCP reset (`SO_LINGER 0`), not a
FIN. A FIN waits behind the unsent tail of the send buffer; the pod's network is
gone before it leaves, and the client (torrent-http-proxy, ingress) notices only
by keepalive, 150s with Go's defaults. Connections whose request finished during
the drain close normally.

`Close` returns only after the handlers are done, cut ones included, except
handlers of hijacked connections (WebSockets) and handlers still running 2s after
the cut (logged as a warning). It must run before the dependencies the handlers
use are closed, so call it right after `cs.Serve` (`serve.Serve()`) returns
instead of leaving it to defer order:

```golang
app.Flags = cs.RegisterShutdownFlags(app.Flags)

// in the web service
gs := cs.NewGracefulServer(cs.ShutdownTimeout(c))
// Serve:  return gs.Serve(&http.Server{Handler: mux}, ln)
// Close:  gs.Close()

// in run()
err := serve.Serve()
web.Close() // drain before the deferred Redis/NATS/... closes
```

Without `RegisterShutdownFlags` the timeout is 0 and every in-flight request is
cut at once; `NewGracefulServer` logs a warning at startup when that happens.

## PG
`PG_SSL=true` encrypts the connection but accepts any server certificate. To make
sure the service talks to its own database, put the text of the CA certificate
(PEM, several are allowed) into `PG_SSL_CA`: logins and queries then always go
over TLS, and only to a server with a certificate issued by that CA for `PG_HOST`
(go-pg still sends query cancel requests in plain text). A value that cannot be
read in full stops the service at start; an empty one counts as not set.

## Example usage

```golang
package main

import (
	cs "github.com/webtor-io/common-services"
	log "github.com/sirupsen/logrus"
	"github.com/urfave/cli"
	s "github.com/webtor-io/torrent-http-proxy/services"
)

func configure(app *cli.App) {
	app.Flags = []cli.Flag{}

	s.RegisterWebFlags(app)
	cs.RegisterProbeFlags(app)

	app.Action = run
}

func run(c *cli.Context) error {
	// Setting ProbeService
	probe := cs.NewProbe(c)
	defer probe.Close()

	// Setting WebService
	web := s.NewWeb(c)
	defer web.Close()

	// Setting ServeService
	serve := cs.NewServe(probe, web)

	// And SERVE!
	err := serve.Serve()
	if err != nil {
		log.WithError(err).Error("Got serve error")
	}
	return err
}
