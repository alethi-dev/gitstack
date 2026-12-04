//go:build mage

package main

import (
	"context"
	"crypto/x509"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pkg/errors"
)

// tlsTarget dispatches `mage tls <sub>`: inspect or renew this worktree's
// sandbox certificate.
func tlsTarget(ctx context.Context) error {
	sub, _ := GetConfig(ctx).sub()
	switch sub {
	case "", "-h", "--help", "help":
		return helpFor("tls")
	}
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	p, err := resolveProfile("sandbox", root)
	if err != nil {
		return err
	}
	if p.Port, err = resolveSandboxPort(p); err != nil {
		return err
	}
	if p.Scheme, err = resolveSandboxScheme(p); err != nil {
		return err
	}
	if p.Host, err = resolveSandboxHost(p); err != nil {
		return err
	}
	switch sub {
	case "status":
		return tlsStatus(ctx, p)
	case "renew":
		return tlsRenew(ctx, p)
	default:
		return unknownSub("tls", sub)
	}
}

// tlsStatus prints the whole TLS picture for this worktree's sandbox: what
// it serves, the mkcert install and CA trust, and the certificate's names
// and expiry. Read-only.
func tlsStatus(ctx context.Context, p Profile) error {
	switch p.Scheme {
	case "":
		fmt.Println("tls: no sandbox in this worktree yet (`mage sandbox up` decides the scheme)")
	case "https":
		fmt.Printf("tls: sandbox serves https at %s\n", p.BaseURL())
	default:
		fmt.Printf("tls: sandbox serves plain http at %s (`mage sandbox reload` switches it to https when mkcert is available)\n", p.BaseURL())
	}
	mode, err := sandboxTLSMode()
	if err != nil {
		fmt.Printf("  mode:     invalid: %v\n", err)
	} else {
		fmt.Printf("  mode:     %s ($%s, applied at `mage sandbox up`/`reload`)\n", mode, sandboxTLSEnv)
	}

	mk, merr := findMkcert(ctx)
	if mk.Bin == "" {
		fmt.Printf("  mkcert:   %v (install it, then `mkcert -install`)\n", merr)
	} else {
		fmt.Printf("  mkcert:   %s\n", mk.Bin)
		fmt.Printf("  CAROOT:   %s\n", mk.CARoot)
		if merr != nil {
			fmt.Printf("  CA:       %v\n", merr)
		} else if ca, err := loadCert(mk.rootCAFile()); err != nil || ca == nil {
			fmt.Printf("  CA:       unreadable %s: %v\n", mk.rootCAFile(), err)
		} else if _, err := ca.Verify(x509.VerifyOptions{}); err != nil {
			fmt.Printf("  CA:       NOT trusted by this machine (%v); run `mkcert -install`\n", err)
		} else {
			fmt.Println("  CA:       installed and trusted by this machine's trust store")
		}
	}

	certFile := tlsCertFile(p)
	cert, cerr := loadCert(certFile)
	switch {
	case cerr != nil:
		fmt.Printf("  cert:     %s unreadable: %v\n", certFile, cerr)
		return nil
	case cert == nil:
		fmt.Printf("  cert:     none yet (%s)\n", certFile)
		return nil
	}
	fmt.Printf("  cert:     %s\n", certFile)
	fmt.Printf("  key:      %s\n", tlsKeyFile(p))
	fmt.Printf("  SANs:     %s\n", strings.Join(certSANs(cert), " "))
	days := int(time.Until(cert.NotAfter).Hours() / 24)
	fmt.Printf("  expires:  %s (in %d days)\n", cert.NotAfter.Format(time.DateOnly), days)
	if err := systemTrusts(cert, p.host()); err != nil {
		fmt.Printf("  trust:    NOT trusted for %s: %v\n", p.host(), err)
	} else {
		fmt.Printf("  trust:    trusted for %s\n", p.host())
	}
	var roots *x509.CertPool
	if merr == nil {
		roots, _ = loadCAPool(mk.rootCAFile())
	}
	_, kerr := os.Stat(tlsKeyFile(p))
	if reason := certRenewReason(cert, kerr == nil, time.Now(), sandboxCertHosts, roots); reason != "" {
		fmt.Printf("  renewal:  due on the next server start (%s)\n", reason)
	} else {
		fmt.Printf("  renewal:  not needed (automatic within %d days of expiry)\n", int(certRenewWindow.Hours()/24))
	}
	return nil
}

// tlsRenew force-regenerates this worktree's sandbox certificate. The running
// server keeps the old one loaded until it restarts.
func tlsRenew(ctx context.Context, p Profile) error {
	if p.Scheme != "https" {
		return errors.New("this worktree's sandbox does not serve https; `mage sandbox reload` " +
			"switches it when mkcert is available (see `mage tls status`)")
	}
	if _, err := ensureSandboxCert(ctx, p, true); err != nil {
		return err
	}
	if serverAlive(p) {
		fmt.Println("tls: the running server still serves the old certificate; run `mage sandbox reload` to pick up the new one")
	}
	return nil
}
