// Files serves files from /workspace over HTTP and counts requests in /tmp/count.
package main

import (
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	workspaceDir = "/workspace"
	countFile    = "/tmp/count"
)

func main() {
	lns, err := listeners()
	if err != nil {
		log.Fatal(err)
	}

	var mu sync.Mutex
	files := http.FileServer(http.Dir(workspaceDir))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		count, err := bumpCount(&mu)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("X-Request-Count", strconv.Itoa(count))
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("PUT /{name...}", func(w http.ResponseWriter, r *http.Request) {
		writeFile(w, r, &mu)
	})
	mux.HandleFunc("POST /{name...}", func(w http.ResponseWriter, r *http.Request) {
		writeFile(w, r, &mu)
	})
	mux.HandleFunc("DELETE /{name...}", func(w http.ResponseWriter, r *http.Request) {
		target, err := workspacePath(r.PathValue("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		count, err := bumpCount(&mu)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := os.Remove(target); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("X-Request-Count", strconv.Itoa(count))
		w.WriteHeader(http.StatusNoContent)
	})

	srv := &http.Server{Handler: mux}
	errc := make(chan error, len(lns))
	for _, ln := range lns {
		go func() {
			errc <- srv.Serve(ln)
		}()
	}
	log.Fatal(<-errc)
}

func workspacePath(name string) (string, error) {
	if name == "" || name == "." || !fs.ValidPath(name) {
		return "", errors.New("invalid file path")
	}
	return filepath.Join(workspaceDir, filepath.FromSlash(name)), nil
}

func writeFile(w http.ResponseWriter, r *http.Request, mu *sync.Mutex) {
	target, err := workspacePath(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	count, err := bumpCount(mu)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := os.WriteFile(target, body, 0o600); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("X-Request-Count", strconv.Itoa(count))
	w.WriteHeader(http.StatusCreated)
}

func bumpCount(mu *sync.Mutex) (int, error) {
	mu.Lock()
	defer mu.Unlock()

	var n int
	data, err := os.ReadFile(countFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	if s := strings.TrimSpace(string(data)); s != "" {
		n, err = strconv.Atoi(s)
		if err != nil {
			return 0, err
		}
	}
	n++
	return n, os.WriteFile(countFile, []byte(strconv.Itoa(n)), 0o600)
}

func listeners() ([]net.Listener, error) {
	if raw := os.Getenv("WISP_LISTEN_FDS"); raw != "" {
		var out []net.Listener
		for part := range strings.SplitSeq(raw, ",") {
			fd, err := strconv.Atoi(part)
			if err != nil {
				return nil, err
			}
			if err := syscall.SetNonblock(fd, true); err != nil {
				return nil, err
			}
			f := os.NewFile(uintptr(fd), "listener")
			ln, err := net.FileListener(f)
			_ = f.Close()
			if err != nil {
				return nil, err
			}
			out = append(out, ln)
		}
		return out, nil
	}
	ln, err := net.Listen("tcp", ":8080")
	if err != nil {
		return nil, err
	}
	return []net.Listener{ln}, nil
}
