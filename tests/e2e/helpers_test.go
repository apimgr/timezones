//go:build e2e

package e2e

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"os"
)

func init() {
	serverIP := os.Getenv("E2E_SERVER_IP")
	certificatePath := os.Getenv("E2E_SERVER_CERT_FILE")
	if serverIP == "" || certificatePath == "" {
		return
	}

	certificatePEM, err := os.ReadFile(certificatePath)
	if err != nil {
		return
	}
	rootCAs, err := x509.SystemCertPool()
	if err != nil || rootCAs == nil {
		rootCAs = x509.NewCertPool()
	}
	if !rootCAs.AppendCertsFromPEM(certificatePEM) {
		return
	}
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return
	}
	transport = transport.Clone()
	transport.Proxy = nil
	transport.TLSClientConfig = &tls.Config{ServerName: "timezones.test", RootCAs: rootCAs}
	dialer := &net.Dialer{}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if host == "timezones.test" {
			host = serverIP
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(host, port))
	}
	http.DefaultTransport = transport
}

func baseURL() string {
	if value := os.Getenv("E2E_BASE_URL"); value != "" {
		return value
	}
	return "http://127.0.0.1:64580"
}

func cdpURL() string {
	if value := os.Getenv("E2E_CDP_ENDPOINT"); value != "" {
		return value
	}
	return "http://127.0.0.1:9222"
}
