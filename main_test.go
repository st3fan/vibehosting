package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type tokenTransport struct{ token string }

func (t tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestAppLifecycle(t *testing.T) {
	s, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.root.Close() })
	mcpURL, _ := parseBase("http://mcp.localhost:8080")
	devURL, _ := parseBase("http://dev.localhost:8080")
	appsURL, _ := parseBase("http://apps.localhost:8080")
	c := cfg{mcpURL, devURL, appsURL, strings.Repeat("A", 32)}
	handler := newHTTP(s, c)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			r.Host = c.mcpURL.Host
		} else if r.Host != c.appsURL.Host {
			r.Host = c.devURL.Host
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	unauth, _ := http.NewRequestWithContext(ctx, "POST", server.URL+"/mcp", strings.NewReader("{}"))
	res, err := server.Client().Do(unauth)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatal(res.StatusCode)
	}
	unauth, _ = http.NewRequestWithContext(ctx, "POST", server.URL+"/mcp", strings.NewReader("{}"))
	unauth.Header.Set("Authorization", "Bearer "+c.token)
	unauth.Header.Set("Origin", "https://other.example")
	res, err = server.Client().Do(unauth)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatal(res.StatusCode)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "vibe-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", HTTPClient: &http.Client{Transport: tokenTransport{c.token}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 6 {
		t.Fatalf("tools: %#v %v", list, err)
	}
	call := func(name string, args map[string]any, fails bool) *mcp.CallToolResult {
		t.Helper()
		got, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || got.IsError != fails {
			t.Fatalf("%s: %#v %v", name, got, err)
		}
		return got
	}
	fetch := func(host, p string, status int) string {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "GET", server.URL+p, nil)
		req.Host = host
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status {
			t.Fatalf("%s %s: %d %s %v", host, p, res.StatusCode, b, err)
		}
		return string(b)
	}
	created := call("create_app", map[string]any{"name": "Three City Clock", "slug": "clock"}, false)
	enc, _ := json.Marshal(created.StructuredContent)
	if !strings.Contains(string(enc), "http://dev.localhost:8080/clock/") {
		t.Fatal(string(enc))
	}
	fetch(c.appsURL.Host, "/clock/", 404)
	req, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/clock/_vibe/events", nil)
	res, err = server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	first, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(first, "data: ") {
		t.Fatalf("SSE: %q %v", first, err)
	}
	_, _ = reader.ReadString('\n')
	write := func(p, body string, fails bool) {
		call("write_file", map[string]any{"app_id": "clock", "path": p, "content": body}, fails)
	}
	write("index.html", "<!doctype html><h1>Toronto, Amsterdam, London</h1>", false)
	second, err := reader.ReadString('\n')
	if err != nil || first == second {
		t.Fatalf("SSE unchanged: %q %v", second, err)
	}
	write("assets/clock.js", "console.log('ok')", false)
	write("../secret", "no", true)
	write("_vibe/reload.js", "no", true)
	call("list_files", map[string]any{"app_id": "clock"}, false)
	call("read_file", map[string]any{"app_id": "clock", "path": "assets/clock.js"}, false)
	if got := fetch(c.devURL.Host, "/clock/", 200); !strings.Contains(got, "reload.js") || !strings.Contains(got, "manifest.webmanifest") {
		t.Fatal(got)
	}
	if got := fetch(c.devURL.Host, "/clock/manifest.webmanifest", 200); !strings.Contains(got, "\"start_url\":\"/clock/\"") {
		t.Fatal(got)
	}
	call("publish_app", map[string]any{"app_id": "clock"}, false)
	write("index.html", "<h1>New dev version</h1>", false)
	if got := fetch(c.appsURL.Host, "/clock/", 200); !strings.Contains(got, "Toronto") || strings.Contains(got, "reload.js") {
		t.Fatal(got)
	}
	fetch(c.appsURL.Host, "/clock/_vibe/events", 404)
	call("delete_file", map[string]any{"app_id": "clock", "path": "assets/clock.js"}, false)
	fetch(c.devURL.Host, "/clock/assets/clock.js", 404)
	fetch(c.appsURL.Host, "/clock/assets/clock.js", 200)
	call("publish_app", map[string]any{"app_id": "clock"}, false)
	if got := fetch(c.appsURL.Host, "/clock/", 200); !strings.Contains(got, "New dev version") {
		t.Fatal(got)
	}
}

func TestPublishedSnapshotSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.create("demo", "Demo"); err != nil {
		t.Fatal(err)
	}
	rev, err := s.publish("demo")
	if err != nil {
		t.Fatal(err)
	}
	s.root.Close()
	s, err = openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.root.Close()
	got, err := s.baseLocked("demo", true)
	if err != nil || !strings.HasSuffix(got, rev) {
		t.Fatalf("snapshot: %q %v", got, err)
	}
	if _, err = s.readLocked("demo", "index.html", true); err != nil {
		t.Fatal(err)
	}
}
