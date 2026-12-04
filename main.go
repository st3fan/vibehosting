package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

type cfg struct {
	mcpURL, devURL, appsURL *url.URL
	token                   string
}

func setting(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
func parseBase(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("invalid base URL %q (expected an HTTP(S) origin)", s)
	}
	u.Path = ""
	return u, nil
}

type appInput struct {
	AppID string `json:"app_id"`
}
type createInput struct {
	Name string `json:"name"`
	Slug string `json:"slug,omitempty"`
}
type fileInput struct {
	AppID string `json:"app_id"`
	Path  string `json:"path"`
}
type writeInput struct {
	AppID   string `json:"app_id"`
	Path    string `json:"path"`
	Content string `json:"content"`
}
type appOutput struct {
	AppID          string `json:"app_id"`
	DevelopmentURL string `json:"development_url"`
	PublishedURL   string `json:"published_url"`
	Published      bool   `json:"published"`
	Revision       string `json:"revision,omitempty"`
}
type filesOutput struct {
	Files []string `json:"files"`
}
type contentOutput struct {
	Content string `json:"content"`
}
type okOutput struct {
	OK bool `json:"ok"`
}

func result(c cfg, id, rev string) appOutput {
	return appOutput{AppID: id, DevelopmentURL: c.devURL.String() + "/" + id + "/", PublishedURL: c.appsURL.String() + "/" + id + "/", Published: rev != "", Revision: rev}
}
func newMCP(s *store, c cfg) http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: "vibehosting", Version: "0.1.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "create_app", Description: "Create an app with a starter index.html, optionally specifying its URL slug."}, func(_ context.Context, _ *mcp.CallToolRequest, in createInput) (*mcp.CallToolResult, appOutput, error) {
		id := in.Slug
		if id == "" {
			words := strings.FieldsFunc(strings.ToLower(in.Name), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') })
			id = strings.Join(words, "-")
		}
		if err := s.create(id, in.Name); err != nil {
			return nil, appOutput{}, err
		}
		return nil, result(c, id, ""), nil
	})
	mcp.AddTool(srv, &mcp.Tool{Name: "list_files", Description: "List paths in the development app."}, func(_ context.Context, _ *mcp.CallToolRequest, in appInput) (*mcp.CallToolResult, filesOutput, error) {
		files, err := s.list(in.AppID)
		return nil, filesOutput{files}, err
	})
	mcp.AddTool(srv, &mcp.Tool{Name: "read_file", Description: "Read a complete UTF-8 development file."}, func(_ context.Context, _ *mcp.CallToolRequest, in fileInput) (*mcp.CallToolResult, contentOutput, error) {
		b, err := s.read(in.AppID, in.Path)
		return nil, contentOutput{string(b)}, err
	})
	mcp.AddTool(srv, &mcp.Tool{Name: "write_file", Description: "Write or replace a complete UTF-8 development file; live preview reloads."}, func(_ context.Context, _ *mcp.CallToolRequest, in writeInput) (*mcp.CallToolResult, okOutput, error) {
		err := s.edit(in.AppID, in.Path, &in.Content)
		return nil, okOutput{err == nil}, err
	})
	mcp.AddTool(srv, &mcp.Tool{Name: "delete_file", Description: "Delete a file from the development app; published files are unchanged."}, func(_ context.Context, _ *mcp.CallToolRequest, in fileInput) (*mcp.CallToolResult, okOutput, error) {
		err := s.edit(in.AppID, in.Path, nil)
		return nil, okOutput{err == nil}, err
	})
	mcp.AddTool(srv, &mcp.Tool{Name: "publish_app", Description: "Replace the live published app with an atomic snapshot of current development files."}, func(_ context.Context, _ *mcp.CallToolRequest, in appInput) (*mcp.CallToolResult, appOutput, error) {
		rev, err := s.publish(in.AppID)
		if err != nil {
			return nil, appOutput{}, err
		}
		return nil, result(c, in.AppID, rev), nil
	})
	// Exact configured Host dispatch and Origin validation protect this named virtual host.
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true})
	digest := sha256.Sum256([]byte(c.token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && origin != c.mcpURL.String() {
			http.Error(w, "invalid origin", http.StatusForbidden)
			return
		}
		auth := r.Header.Get("Authorization")
		scheme, supplied, found := strings.Cut(auth, " ")
		actual := sha256.Sum256([]byte(supplied))
		if !found || !strings.EqualFold(scheme, "Bearer") || c.token == "" || subtle.ConstantTimeCompare(digest[:], actual[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "bearer token required", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 7<<20)
		transport.ServeHTTP(w, r)
	})
}

func icon(size int) []byte {
	im := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			col := color.RGBA{30, 28, 50, 255}
			dx, dy := 64*x/size, 64*y/size
			if dy >= 16 && dy <= 46 {
				d := dy - 16
				if (dx >= 14+d/2 && dx <= 20+d/2) || (dx >= 44-d/2 && dx <= 50-d/2) {
					col = color.RGBA{153, 247, 206, 255}
				}
			}
			im.SetRGBA(x, y, col)
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, im)
	return b.Bytes()
}

const liveJS = "(()=>{const s=document.currentScript;const e=new EventSource(s.src.replace(/reload\\.js$/,'events'));e.onmessage=({data})=>{if(data!==s.dataset.revision){e.close();location.reload()}}})();"

func decorateHTML(body []byte, id, revision string) ([]byte, error) {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	var head *html.Node
	for n := range doc.Descendants() {
		if n.Type == html.ElementNode && n.DataAtom == atom.Head {
			head = n
			break
		}
	}
	if head == nil {
		return nil, errors.New("missing HTML head")
	}
	prefix := "/" + id + "/"
	link := func(rel, href string) {
		head.AppendChild(&html.Node{Type: html.ElementNode, DataAtom: atom.Link, Data: "link", Attr: []html.Attribute{{Key: "rel", Val: rel}, {Key: "href", Val: href}}})
	}
	for n := head.FirstChild; n != nil; {
		next := n.NextSibling
		if n.DataAtom == atom.Link {
			for _, a := range n.Attr {
				if a.Key == "rel" && strings.EqualFold(a.Val, "manifest") {
					head.RemoveChild(n)
					break
				}
			}
		}
		n = next
	}
	link("manifest", prefix+"manifest.webmanifest")
	link("apple-touch-icon", prefix+"_vibe/icon-192.png")
	if revision != "" {
		head.AppendChild(&html.Node{Type: html.ElementNode, DataAtom: atom.Script, Data: "script", Attr: []html.Attribute{{Key: "src", Val: prefix + "_vibe/reload.js"}, {Key: "data-revision", Val: revision}}})
	}
	var out bytes.Buffer
	err = html.Render(&out, doc)
	return out.Bytes(), err
}

func liveEvents(w http.ResponseWriter, r *http.Request, s *store, id string) {
	c, cancel, err := s.subscribe(id)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			http.NotFound(w, r)
		} else {
			http.Error(w, "live preview unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	beats := time.NewTicker(15 * time.Second)
	defer beats.Stop()
	send := func(line string) error {
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprint(w, line); err != nil {
			return err
		}
		return rc.Flush()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case rev := <-c:
			if send("data: "+rev+"\n\n") != nil {
				return
			}
		case <-beats.C:
			if send(": keepalive\n\n") != nil {
				return
			}
		}
	}
}

func newHTTP(s *store, c cfg) http.Handler {
	api := newMCP(s, c)
	icons := map[string][]byte{"_vibe/icon-192.png": icon(192), "_vibe/icon-512.png": icon(512)}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store, no-transform")
		if r.URL.Path == "/healthz" && r.Method == "GET" {
			w.Write([]byte("ok\n"))
			return
		}
		if strings.EqualFold(r.Host, c.mcpURL.Host) {
			if r.URL.Path == "/mcp" {
				api.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
			return
		}
		published := strings.EqualFold(r.Host, c.appsURL.Host)
		if !published && !strings.EqualFold(r.Host, c.devURL.Host) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Security-Policy", "worker-src 'none'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != "GET" && r.Method != "HEAD" {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", 405)
			return
		}
		id, f, slash := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if !appID(id) {
			http.NotFound(w, r)
			return
		}
		if !slash {
			to := r.URL
			copy := *to
			copy.Path += "/"
			copy.RawPath = ""
			http.Redirect(w, r, copy.RequestURI(), 308)
			return
		}
		if f == "_vibe/events" && !published && r.Method == "GET" {
			liveEvents(w, r, s, id)
			return
		}
		if f == "" {
			f = "index.html"
		}
		var b []byte
		var ct, rev string
		err := func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			base, err := s.baseLocked(id, published)
			if err != nil {
				return err
			}
			name, err := s.root.ReadFile(path.Join(id, "name"))
			if err != nil {
				return err
			}
			switch {
			case f == "manifest.webmanifest":
				prefix := "/" + id + "/"
				ct = "application/manifest+json"
				b, err = json.Marshal(map[string]any{"id": prefix, "name": string(name), "short_name": string(name), "start_url": prefix, "scope": prefix, "display": "standalone", "background_color": "#1e1c32", "theme_color": "#1e1c32", "icons": []map[string]string{
					{"src": prefix + "_vibe/icon-192.png", "sizes": "192x192", "type": "image/png"}, {"src": prefix + "_vibe/icon-512.png", "sizes": "512x512", "type": "image/png"},
				}})
				return err
			case icons[f] != nil:
				b = icons[f]
				ct = "image/png"
				return nil
			case f == "_vibe/reload.js" && !published:
				b = []byte(liveJS)
				ct = "text/javascript; charset=utf-8"
				return nil
			}
			if !safePath(f) {
				return fs.ErrNotExist
			}
			b, err = s.root.ReadFile(path.Join(base, f))
			if err != nil {
				return err
			}
			ct = mime.TypeByExtension(strings.ToLower(path.Ext(f)))
			if strings.HasPrefix(ct, "text/html") && !published {
				rev = s.revisionLocked(id)
			}
			return nil
		}()
		if errors.Is(err, notPublished) {
			http.Error(w, "This app has not been published.", 404)
			return
		}
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(ct, "text/html") {
			b, err = decorateHTML(b, id, rev)
			if err != nil {
				http.Error(w, "invalid HTML", 500)
				return
			}
		}
		if ct == "" {
			ct = "text/plain; charset=utf-8"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		if r.Method == "GET" {
			_, _ = w.Write(b)
		}
	})
}

func main() {
	token := os.Getenv("VIBE_MCP_TOKEN")
	if len(token) < 32 || strings.ContainsAny(token, " \t\r\n") {
		log.Fatal("VIBE_MCP_TOKEN must contain at least 32 non-whitespace characters")
	}
	args := [][2]string{{"VIBE_MCP_URL", "http://mcp.localhost:8080"}, {"VIBE_DEV_URL", "http://dev.localhost:8080"}, {"VIBE_APPS_URL", "http://apps.localhost:8080"}}
	urls := make([]*url.URL, 0, 3)
	for _, p := range args {
		u, err := parseBase(setting(p[0], p[1]))
		if err != nil {
			log.Fatal(err)
		}
		for _, prev := range urls {
			if strings.EqualFold(prev.Hostname(), u.Hostname()) {
				log.Fatal("configure distinct hostnames for MCP, development, and published apps")
			}
		}
		urls = append(urls, u)
	}
	s, err := openStore(setting("VIBE_DATA", "./data"))
	if err != nil {
		log.Fatal(err)
	}
	defer s.root.Close()
	server := &http.Server{Addr: setting("VIBE_LISTEN", ":8080"), Handler: newHTTP(s, cfg{urls[0], urls[1], urls[2], token}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	log.Printf("Vibehosting serving %s; persistent data: %s", server.Addr, absDir(setting("VIBE_DATA", "./data")))
	log.Fatal(server.ListenAndServe())
}
