// qa-gateway serves the DCR cloud RPC methods over HTTP and JSON, so QA can
// test the cloud from any language. It holds one client certificate and dials
// one cloud, chosen at start; a request cannot change either.
//
// Run one gateway per environment, each with its own certificate and port:
//
//	QA_GATEWAY_TOKEN=... go run ./cmd/qa-gateway \
//	  -profile prod -addr cloud.mygaru.com:7937 \
//	  -cert client.pem -key client-key.pem -listen 127.0.0.1:8080
//
// The README next to this file describes the endpoints, the answers and how
// to call them.
package main

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	dcr "github.com/mygaru/dcr-sdk"
	"github.com/mygaru/dcr-sdk/pkg/client"
)

// tokenEnv names the environment variable that holds the gateway token. The
// token is not a flag, so it does not end up in shell history or ps output.
const tokenEnv = "QA_GATEWAY_TOKEN"

var (
	profile    = flag.String("profile", "", "Name of the environment, shown in /healthz and the log, e.g. prod or stage (required)")
	listen     = flag.String("listen", "127.0.0.1:8080", "Address the HTTP server listens on")
	addr       = flag.String("addr", "cloud.mygaru.com:7937", "DCR cloud RPC address")
	serverName = flag.String("serverName", "", "Name the RPC server certificate is verified for; the host of -addr when empty")
	serverCA   = flag.String("serverCA", "", "PEM CA the RPC server certificate is verified against; the system roots when empty")
	clientCA   = flag.String("clientCA", "", "PEM CA the client certificate is checked against before dialing; the myGaru CA the SDK carries when empty")
	certPath   = flag.String("cert", "", "PEM client certificate, intermediates may follow (required)")
	keyPath    = flag.String("key", "", "PEM private key of -cert (required)")
	timeout    = flag.Duration("timeout", 5*time.Second, "Dial and request timeout")
)

func main() {
	flag.Parse()
	if err := run(); err != nil {
		log.Fatalf("qa-gateway: %v", err)
	}
}

func run() error {
	if err := checkFlags(); err != nil {
		return err
	}
	token := os.Getenv(tokenEnv)
	if token == "" {
		return fmt.Errorf("set %s to the token the callers send; the gateway holds a client certificate and refuses to run without one", tokenEnv)
	}

	cli, err := newClient()
	if err != nil {
		return err
	}

	g := &gateway{
		cli:     cli,
		profile: *profile,
		token:   token,
		logf:    log.Printf,
	}

	if !isLoopback(*listen) {
		log.Printf("WARNING: %s is not a loopback address; every host that can reach it can send requests with this client certificate", *listen)
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           g.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Printf("qa-gateway: profile=%s cloud=%s serverName=%s listen=%s", *profile, *addr, serverNameOf(), *listen)

	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

func checkFlags() error {
	switch {
	case *profile == "":
		return errors.New("-profile is required, e.g. -profile stage")
	case *certPath == "" || *keyPath == "":
		return errors.New("-cert and -key are required")
	}
	return nil
}

// newClient loads the certificate and dials the cloud. The certificate is saved
// back over -cert and -key when the SDK renews it, so a restart keeps the
// renewed one; see tech.md, "Certificate renewal".
func newClient() (*client.ShardedClient, error) {
	certPEM, err := os.ReadFile(*certPath)
	if err != nil {
		return nil, fmt.Errorf("-cert: %w", err)
	}
	keyPEM, err := os.ReadFile(*keyPath)
	if err != nil {
		return nil, fmt.Errorf("-key: %w", err)
	}

	cfg := dcr.MTLSConfig{
		CertPEM:    certPEM,
		KeyPEM:     keyPEM,
		ServerName: serverNameOf(),
		OnRenewed:  dcr.SaveToFiles(*certPath, *keyPath),
	}
	if cfg.ServerRootCAs, err = loadPool(*serverCA); err != nil {
		return nil, fmt.Errorf("-serverCA: %w", err)
	}
	if cfg.ClientCertRoots, err = loadPool(*clientCA); err != nil {
		return nil, fmt.Errorf("-clientCA: %w", err)
	}

	cli, err := dcr.NewWithMTLS(&client.Configuration{
		Addrs: *addr,
		// A QA gateway sends a handful of requests at a time, so it does not
		// need the production pool sizes of tech.md.
		MaximumSimultaneousConnections: 4,
		MaxRequestDuration:             *timeout,
		MaxDialDuration:                *timeout,
	}, cfg)
	if err != nil {
		return nil, fmt.Errorf("client certificate refused before dialing (pass the issuing CA in -clientCA if it is not the myGaru CA): %w", err)
	}
	return cli, nil
}

// serverNameOf is the name the RPC server certificate is verified for: -serverName,
// or the host of -addr.
func serverNameOf() string {
	if *serverName != "" {
		return *serverName
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return *addr
	}
	return host
}

// loadPool reads a PEM CA bundle. An empty path means "use the default".
func loadPool(path string) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s holds no PEM certificate", path)
	}
	return pool, nil
}

func isLoopback(listenAddr string) bool {
	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
