package iot

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"time"
)

// NewMTLSConfig loads a server certificate/key pair and client CA certificate
// from disk and returns a *tls.Config enforcing tls.RequireAndVerifyClientCert.
func NewMTLSConfig(certFile, keyFile, clientCAFile string) (*tls.Config, error) {
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, err
	}
	caPEM, err := os.ReadFile(clientCAFile)
	if err != nil {
		return nil, err
	}
	return NewMTLSConfigFromPEM(certPEM, keyPEM, caPEM)
}

// NewMTLSConfigFromPEM builds a *tls.Config from PEM-encoded server cert/key
// and client CA bytes, enforcing tls.RequireAndVerifyClientCert.
func NewMTLSConfigFromPEM(certPEM, keyPEM, clientCAPEM []byte) (*tls.Config, error) {
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(clientCAPEM) {
		return nil, errors.New("iot/tls: failed to parse client CA PEM")
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientCAs:    caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	}, nil
}

// ListenTLS binds to addr with TLS/mTLS and serves incoming MQTT v3.1.1 connections.
func (b *Broker) ListenTLS(addr string, tlsCfg *tls.Config) error {
	if tlsCfg == nil {
		return errors.New("iot/tls: tlsCfg cannot be nil")
	}
	ln, err := tls.Listen("tcp", addr, tlsCfg)
	if err != nil {
		return err
	}
	return b.Serve(ln)
}

// DialTLS connects to an MQTT v3.1.1 broker over TLS/mTLS and performs the
// CONNECT/CONNACK handshake.
func DialTLS(addr, clientID string, tlsCfg *tls.Config, opts ...ClientOption) (*Client, error) {
	cfg := buildClientConfig(opts)
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
	if err != nil {
		return nil, err
	}
	return dialWithConn(conn, clientID, cfg)
}
