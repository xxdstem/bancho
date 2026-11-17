package main

import (
	"bancho/common"
	"bancho/common/log"
	"bancho/handlers"
	"bancho/lazer"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/ioutil"
	stdlog "log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
)

const ProtocolVersion = 19

var cnf Config

type gzipResponseWriter struct {
	io.Writer
	http.ResponseWriter
}

func (w gzipResponseWriter) Write(b []byte) (int, error) {
	return w.Writer.Write(b)
}

type Config struct {
	DSN                       string                `json:"dsn"`
	Port                      int                   `json:"port"`
	Debug                     bool                  `json:"debug"`
	ListenAddress             string                `json:"listen_address"`
	TLSCertFile               string                `json:"tls_cert_file"`
	TLSKeyFile                string                `json:"tls_key_file"`
	TLSAdditionalCertificates []TLSCertificateFiles `json:"tls_additional_certificates"`
	LogFile                   string                `json:"log_file"`
	Lazer                     *lazer.Config         `json:"lazer"`
}

type TLSCertificateFiles struct {
	CertFile string `json:"cert_file"`
	KeyFile  string `json:"key_file"`
}

type ConnectionHandler struct{}

func (c ConnectionHandler) serveHTTPReal(w http.ResponseWriter, r *http.Request) {
	begin := time.Now()
	w.Header().Add("Content-Type", "text/html; charset=utf-8")

	if r.Method != "POST" || r.UserAgent() != "osu!" {
		return
	}

	// Get data from request body
	data, err := ioutil.ReadAll(r.Body)
	if err != nil {
		log.Error("Error while attempting to understand request:", err)
		return
	}

	// We're not using .Add() because it capitalizes the string automatically. We'd rather not.
	w.Header()["cho-protocol"] = []string{strconv.Itoa(ProtocolVersion)}
	w.Header().Add("Vary", "Accept-Encoding")

	// Handle the packet
	buf := new(bytes.Buffer)
	newToken, err := handlers.Handle(data, buf, r.Header.Get("osu-token"))
	if err != nil {
		log.Error("Error in bancho:", err)
	}

	// Finish it up.
	if newToken != "" {
		w.Header()["cho-token"] = []string{newToken}
	}
	io.Copy(w, buf)
	log.Debug("> Request end - time took: %s\n", time.Since(begin).String())
}

func (c ConnectionHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		c.serveHTTPReal(w, r)
		return
	}
	// Set up the chunked transfer.
	flusher, ok := w.(http.Flusher)
	if !ok {
		log.Error("expected http.ResponseWriter to be an http.Flusher")
		return
	}
	w.Header().Set("Content-Encoding", "gzip")
	gz := gzip.NewWriter(w)
	defer gz.Close()
	gzr := gzipResponseWriter{Writer: gz, ResponseWriter: w}
	c.serveHTTPReal(gzr, r)
	flusher.Flush()
}

func initConfig(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read configuration: %w", err)
	}
	cnf = Config{}
	if err := json.Unmarshal(data, &cnf); err != nil {
		return fmt.Errorf("decode configuration: %w", err)
	}
	if dsn := os.Getenv("BANCHO_DSN"); dsn != "" {
		cnf.DSN = dsn
	}
	if cnf.DSN == "" && !testAuthEnabled() {
		return fmt.Errorf("set dsn in configuration or BANCHO_DSN")
	}
	if cnf.LogFile == "" {
		cnf.LogFile = "data/bancho.log"
	}
	if cnf.Port < 0 || cnf.Port > 65535 {
		return fmt.Errorf("invalid port")
	}
	if cnf.Lazer != nil {
		if secret := os.Getenv("BANCHO_LAZER_CLIENT_SECRET"); secret != "" {
			cnf.Lazer.ClientSecret = secret
		}
	}
	return nil
}

func main() {
	configPath := flag.String("config", "config.json", "configuration file")
	flag.Parse()
	if err := run(*configPath); err != nil {
		log.Error(err)
		os.Exit(1)
	}
}

func run(configPath string) error {
	if err := initConfig(configPath); err != nil {
		return err
	}
	closeLogging, err := setupLogging(cnf.LogFile)
	if err != nil {
		return err
	}
	defer closeLogging()
	stdlog.Printf("server: logging to %s", cnf.LogFile)
	common.Init()
	db, err := connectDatabase(cnf.DSN)
	if err != nil && !testAuthEnabled() {
		return fmt.Errorf("connect to mysql: %w", err)
	}
	common.DB = db
	var repo lazer.Repository
	if db != nil {
		defer db.Close()
		repo = &lazer.RippleRepository{DB: db}
		stdlog.Printf("server: connected to mysql")
	} else {
		stdlog.Printf("server: mysql unavailable; serving the enabled test account without a database")
	}
	var stableHandler http.Handler = &ConnectionHandler{}
	if db == nil {
		stableHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "Stable requires a database. The lazer test account is available via /oauth/token.", http.StatusServiceUnavailable)
		})
	}
	var lazerHandler http.Handler
	if cnf.Lazer != nil && cnf.Lazer.Enabled {
		if ripple, ok := repo.(*lazer.RippleRepository); ok {
			ripple.AssetBaseURL = cnf.Lazer.AssetBaseURL
		}
		api, err := lazer.NewServer(repo, *cnf.Lazer)
		if err != nil {
			return fmt.Errorf("initialize lazer: %w", err)
		}
		defer api.Close()
		lazerHandler = api
		stdlog.Printf("%s", api.String())
	}
	return startProxy(routeHandler(stableHandler, lazerHandler))
}

func testAuthEnabled() bool {
	return cnf.Lazer != nil && cnf.Lazer.Enabled && cnf.Lazer.TestAuthEnabled
}

func connectDatabase(dsn string) (*sqlx.DB, error) {
	if dsn == "" {
		return nil, fmt.Errorf("no database configured")
	}
	db, err := sqlx.Open("mysql", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func routeHandler(stable http.Handler, api http.Handler) http.Handler {
	return lazer.LogRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if api != nil && lazer.Handles(r.URL.Path) {
			api.ServeHTTP(w, r)
			return
		}
		stable.ServeHTTP(w, r)
	}))
}
