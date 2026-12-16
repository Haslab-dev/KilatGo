package kilatgo

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log"
	"os"
)

// ListenTLS starts the standard net/http server with TLS (HTTPS / HTTP/2).
func (a *App) ListenTLS(addr, certFile, keyFile string) error {
	srv := a.newServer(addr)
	if !a.config.DisableStartupMessage {
		log.Printf("⚡ %s (TLS) listening on https://localhost%s", a.config.AppName, srv.Addr)
	}
	return srv.ListenAndServeTLS(certFile, keyFile)
}

// ListenTLSConfig starts the standard net/http server using a custom *tls.Config.
func (a *App) ListenTLSConfig(addr string, tlsCfg *tls.Config) error {
	srv := a.newServer(addr)
	srv.TLSConfig = tlsCfg
	if !a.config.DisableStartupMessage {
		log.Printf("⚡ %s (TLS) listening on https://localhost%s", a.config.AppName, srv.Addr)
	}
	return srv.ListenAndServeTLS("", "")
}

// ListenMTLS starts the standard net/http server with mutual TLS (mTLS),
// requiring and verifying client certificates against clientCAFile.
func (a *App) ListenMTLS(addr, certFile, keyFile, clientCAFile string) error {
	caPEM, err := os.ReadFile(clientCAFile)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return errors.New("kilatgo: failed to parse client CA PEM")
	}
	srv := a.newServer(addr)
	srv.TLSConfig = &tls.Config{
		ClientCAs:  pool,
		ClientAuth: tls.RequireAndVerifyClientCert,
		MinVersion: tls.VersionTLS12,
	}
	if !a.config.DisableStartupMessage {
		log.Printf("⚡ %s (mTLS) listening on https://localhost%s", a.config.AppName, srv.Addr)
	}
	return srv.ListenAndServeTLS(certFile, keyFile)
}
