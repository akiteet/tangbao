package main

import (
	"crypto/x509"

	"github.com/egoist/mygo/netproxy"
)

// setRootPool makes every HTTP request of this process (including
// mygo.Updater's feed checks, which go through netproxy.Transport, the
// same transport mygo's httpGet uses) trust only pool. The app itself
// keeps the system root pool; this exists solely for the smoke runner.
func setRootPool(pool *x509.CertPool) {
	t := netproxy.Transport()
	t.TLSClientConfig.RootCAs = pool
}
