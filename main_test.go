package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStableAndLazerRoutesRemainSeparate(t *testing.T) {
	stable := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Handler", "stable")
		w.WriteHeader(204)
	})
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Header().Set("X-Handler", "lazer"); w.WriteHeader(204) })
	for _, test := range []struct{ method, path, want string }{
		{"POST", "/", "stable"}, {"GET", "/", "stable"}, {"GET", "/web/osu-getfriends.php", "stable"},
		{"POST", "/oauth/token", "lazer"}, {"GET", "/api/v2/me", "lazer"}, {"POST", "/signalr/spectator/negotiate", "lazer"},
		{"POST", "/metadata/negotiate", "lazer"}, {"GET", "/spectator", "lazer"}, {"POST", "/multiplayer/negotiate", "lazer"},
	} {
		recorder := httptest.NewRecorder()
		routeHandler(stable, api).ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))
		if actual := recorder.Header().Get("X-Handler"); actual != test.want {
			t.Errorf("%s %s: %s, want %s", test.method, test.path, actual, test.want)
		}
	}
	recorder := httptest.NewRecorder()
	routeHandler(stable, nil).ServeHTTP(recorder, httptest.NewRequest("GET", "/api/v2/me", nil))
	if recorder.Header().Get("X-Handler") != "stable" {
		t.Fatal("disabled lazer changed legacy routing")
	}
}

func TestNoDatabaseConfigurationRequiresExplicitTestAuth(t *testing.T) {
	previous := cnf
	t.Cleanup(func() { cnf = previous })
	t.Setenv("BANCHO_DSN", "")
	for _, entry := range []struct {
		lazer map[string]any
		valid bool
	}{
		{map[string]any{"enabled": true, "test_auth_enabled": true}, true},
		{map[string]any{"enabled": true, "test_auth_enabled": false}, false},
		{map[string]any{"enabled": false, "test_auth_enabled": true}, false},
	} {
		config := map[string]any{"dsn": "", "lazer": entry.lazer}
		encoded, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, encoded, 0600); err != nil {
			t.Fatal(err)
		}
		if err := initConfig(path); (err == nil) != entry.valid {
			t.Fatalf("valid=%t, error=%v", entry.valid, err)
		}
	}
}

func TestRequestLoggingOmitsCredentialsAndPreservesResponse(t *testing.T) {
	previous := log.Writer()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	handler := routeHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(418)
		io.WriteString(w, "response-private-secret")
	}), nil)
	req := httptest.NewRequest("POST", "http://osu.ppy.sh/oauth/token?access_token=query-private-secret", strings.NewReader("password=body-private-secret"))
	req.Header.Set("Authorization", "Bearer header-private-secret")
	req.Header.Set("Cookie", "session=cookie-private-secret")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != 418 || w.Body.String() != "response-private-secret" || w.Header().Get("X-Request-ID") == "" {
		t.Fatal("request logging changed the response")
	}
	text := logs.String()
	if !strings.Contains(text, "http.begin") || !strings.Contains(text, "http.end") || !strings.Contains(text, "status=418") {
		t.Fatal("request diagnostics missing")
	}
	for _, secret := range []string{"query-private-secret", "body-private-secret", "header-private-secret", "cookie-private-secret", "response-private-secret"} {
		if strings.Contains(text, secret) {
			t.Fatal("HTTP logs leaked a credential")
		}
	}
}
