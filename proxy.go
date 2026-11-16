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
	if (certFile == "") != (keyFile == "") {
		return fmt.Errorf("both tls_cert_file and tls_key_file are required for TLS")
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
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	stdlog.Printf("server: listening on %s tls=%t", address, certFile != "")
	if certFile != "" {
		return server.ListenAndServeTLS(certFile, keyFile)
	}
	return server.ListenAndServe()
}
