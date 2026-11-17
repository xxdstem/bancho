package main

import (
	"crypto/tls"
	"fmt"
	stdlog "log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"time"
)

// NewProxy takes target host and creates a reverse proxy
func NewProxy(targetHost string) (*httputil.ReverseProxy, error) {
	url, err := url.Parse(targetHost)
	if err != nil {
		return nil, err
	}

	return httputil.NewSingleHostReverseProxy(url), nil
}

// ProxyRequestHandler handles the http request using proxy
func ProxyRequestHandler(proxy *httputil.ReverseProxy, handler *http.Handler) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r)
	}
}

func startProxy(handler http.Handler) error {
	certFile, keyFile := cnf.TLSCertFile, cnf.TLSKeyFile
	if certFile == "" && keyFile == "" {
		if _, err := os.Stat("cuttingedge.crt"); err == nil {
			if _, err := os.Stat("cuttingedge.key"); err == nil {
				certFile, keyFile = "cuttingedge.crt", "cuttingedge.key"
			}
		}
	}
	tlsConfig, err := loadServerTLS(certFile, keyFile, cnf.TLSAdditionalCertificates)
	if err != nil {
		return err
	}
	address := cnf.ListenAddress
	if address == "" {
		port := cnf.Port
		if port == 0 {
			if certFile != "" {
				port = 443
			} else {
				port = 8080
			}
		}
		address = ":" + strconv.Itoa(port)
	}
	server := &http.Server{Addr: address, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second,
		TLSConfig: tlsConfig}
	stdlog.Printf("server: listening on %s tls=%t", address, certFile != "")
	if certFile != "" {
		return server.ListenAndServeTLS("", "")
	}
	return server.ListenAndServe()
}

func loadServerTLS(certFile, keyFile string, additional []TLSCertificateFiles) (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if (certFile == "") != (keyFile == "") {
		return nil, fmt.Errorf("both tls_cert_file and tls_key_file are required for TLS")
	}
	if certFile == "" {
		if len(additional) != 0 {
			return nil, fmt.Errorf("tls_additional_certificates requires a primary TLS certificate")
		}
		return config, nil
	}
	files := append([]TLSCertificateFiles{{CertFile: certFile, KeyFile: keyFile}}, additional...)
	for _, pair := range files {
		if pair.CertFile == "" || pair.KeyFile == "" {
			return nil, fmt.Errorf("each TLS certificate requires cert_file and key_file")
		}
		certificate, err := tls.LoadX509KeyPair(pair.CertFile, pair.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("load TLS certificate %q: %w", pair.CertFile, err)
		}
		config.Certificates = append(config.Certificates, certificate)
	}
	// crypto/tls selects the first compatible certificate for the client's SNI.
	// A second certificate can cover spectator.osu.ppy.sh alongside *.ppy.sh.
	return config, nil
}
