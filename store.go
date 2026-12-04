package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

const maxFile = 1 << 20
const maxFiles = 128

var slugRE = regexp.MustCompile("^[a-z0-9]+(-[a-z0-9]+)*$")
var segmentRE = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]*$")
var revisionRE = regexp.MustCompile("^[a-f0-9]{32}$")
var notPublished = errors.New("app is not published")

type store struct {
	mu        sync.Mutex
	root      *os.Root
	watchers  map[string]map[chan string]struct{}
	revisions map[string]string
}

func openStore(dir string) (*store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &store{root: r, watchers: make(map[string]map[chan string]struct{}), revisions: make(map[string]string)}, nil
}

func appID(id string) bool { return len(id) <= 63 && slugRE.MatchString(id) }
func safePath(p string) bool {
	if len(p) == 0 || len(p) > 240 || !fs.ValidPath(p) {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if !segmentRE.MatchString(part) || strings.HasSuffix(part, ".") {
			return false
		}
	}
	switch strings.ToLower(strings.Split(p, "/")[0]) {
	case "_vibe", "manifest.webmanifest":
		return false
	}
	return true
}
func randomID() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

func (s *store) atomic(p string, b []byte) error {
	tmp := path.Join(path.Dir(p), ".write-"+randomID())
	if err := s.root.WriteFile(tmp, b, 0600); err != nil {
		_ = s.root.Remove(tmp)
		return err
	}
	defer s.root.Remove(tmp)
	return s.root.Rename(tmp, p)
}
func (s *store) create(id, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !appID(id) || strings.TrimSpace(name) == "" || len(name) > 120 {
		return errors.New("expected a name and a lowercase URL slug")
	}
	if err := s.root.Mkdir(id, 0700); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = s.root.RemoveAll(id)
		}
	}()
	if err := s.root.Mkdir(path.Join(id, "dev"), 0700); err != nil {
		return err
	}
	if err := s.atomic(path.Join(id, "name"), []byte(name)); err != nil {
		return err
	}
	if err := s.atomic(path.Join(id, "dev", "index.html"), []byte("<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>New app</title></head><body><h1>New app</h1></body></html>")); err != nil {
		return err
	}
	ok = true
	return nil
}
func (s *store) filesLocked(base string) ([]string, error) {
	files := []string{}
	err := fs.WalkDir(s.root.FS(), base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(p, base+"/")
		if !safePath(rel) || !d.Type().IsRegular() {
			return fmt.Errorf("unexpected file in app: %s", rel)
		}
		files = append(files, rel)
		return nil
	})
	return files, err
}
func (s *store) list(id string) ([]string, error) {
	if !appID(id) {
		return nil, errors.New("invalid app_id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.filesLocked(path.Join(id, "dev"))
}
func (s *store) baseLocked(id string, published bool) (string, error) {
	if !appID(id) {
		return "", errors.New("invalid app_id")
	}
	if !published {
		return path.Join(id, "dev"), nil
	}
	b, err := s.root.ReadFile(path.Join(id, "current"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", notPublished
	}
	if err != nil {
		return "", err
	}
	if !revisionRE.Match(b) {
		return "", errors.New("invalid published pointer")
	}
	return path.Join(id, "releases", string(b)), nil
}
func (s *store) readLocked(id, p string, published bool) ([]byte, error) {
	if !safePath(p) {
		return nil, errors.New("invalid file path")
	}
	b, err := s.baseLocked(id, published)
	if err != nil {
		return nil, err
	}
	return s.root.ReadFile(path.Join(b, p))
}
func (s *store) read(id, p string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readLocked(id, p, false)
}
func (s *store) edit(id, p string, data *string) error {
	if !appID(id) || !safePath(p) {
		return errors.New("invalid app_id or file path")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	base := path.Join(id, "dev")
	if _, err := s.root.Stat(base); err != nil {
		return err
	}
	dest := path.Join(base, p)
	if data == nil {
		info, err := s.root.Lstat(dest)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("not a regular file")
		}
		if err = s.root.Remove(dest); err != nil {
			return err
		}
		for d := path.Dir(dest); d != base; d = path.Dir(d) {
			if err = s.root.Remove(d); err != nil {
				break
			}
		}
	} else {
		if len(*data) > maxFile || !utf8.ValidString(*data) {
			return errors.New("file must be UTF-8 and at most 1 MiB")
		}
		if _, err := s.root.Lstat(dest); errors.Is(err, fs.ErrNotExist) {
			files, err := s.filesLocked(base)
			if err != nil {
				return err
			}
			if len(files) >= maxFiles {
				return errors.New("app file limit reached")
			}
		} else if err != nil {
			return err
		}
		if err := s.root.MkdirAll(path.Dir(dest), 0700); err != nil {
			return err
		}
		if err := s.atomic(dest, []byte(*data)); err != nil {
			return err
		}
	}
	s.changedLocked(id)
	return nil
}
func (s *store) publish(id string) (string, error) {
	if !appID(id) {
		return "", errors.New("invalid app_id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.readLocked(id, "index.html", false); err != nil {
		return "", fmt.Errorf("publish requires index.html: %w", err)
	}
	base := path.Join(id, "dev")
	files, err := s.filesLocked(base)
	if err != nil {
		return "", err
	}
	old, _ := s.root.ReadFile(path.Join(id, "current"))
	rev := randomID()
	dest := path.Join(id, "releases", rev)
	if err = s.root.MkdirAll(dest, 0700); err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			_ = s.root.RemoveAll(dest)
		}
	}()
	for _, p := range files {
		from := path.Join(base, p)
		to := path.Join(dest, p)
		b, err := s.root.ReadFile(from)
		if err != nil {
			return "", err
		}
		if err = s.root.MkdirAll(path.Dir(to), 0700); err != nil {
			return "", err
		}
		if err = s.root.WriteFile(to, b, 0600); err != nil {
			return "", err
		}
	}
	if err = s.atomic(path.Join(id, "current"), []byte(rev)); err != nil {
		return "", err
	}
	ok = true
	if revisionRE.Match(old) {
		_ = s.root.RemoveAll(path.Join(id, "releases", string(old)))
	}
	return rev, nil
}
func (s *store) revisionLocked(id string) string {
	if s.revisions[id] == "" {
		s.revisions[id] = randomID()
	}
	return s.revisions[id]
}
func (s *store) changedLocked(id string) {
	rev := randomID()
	s.revisions[id] = rev
	for c := range s.watchers[id] {
		select {
		case <-c:
		default:
		}
		c <- rev
	}
}
func (s *store) subscribe(id string) (chan string, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.root.Stat(path.Join(id, "dev")); err != nil {
		return nil, nil, err
	}
	c := make(chan string, 1)
	if s.watchers[id] == nil {
		s.watchers[id] = make(map[chan string]struct{})
	}
	if len(s.watchers[id]) >= 64 {
		return nil, nil, errors.New("too many live previews")
	}
	s.watchers[id][c] = struct{}{}
	c <- s.revisionLocked(id)
	return c, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.watchers[id], c)
		if len(s.watchers[id]) == 0 {
			delete(s.watchers, id)
		}
	}, nil
}

func absDir(p string) string {
	s, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return s
}
