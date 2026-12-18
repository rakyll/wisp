// Files persists POST bodies in /workspace/message and counts requests in /tmp/count.
package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	countFile   = "/tmp/count"
	messageFile = "/workspace/message"
)

func main() {
	ln, err := listen()
	if err != nil {
		log.Fatal(err)
	}

	session := os.Getenv("WISP_SESSION")
	var mu sync.Mutex

	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		count, err := bumpCount()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		msg, err := os.ReadFile(messageFile)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, "Hello %s #%d: %s\n", session, count, msg)
	})
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		mu.Lock()
		defer mu.Unlock()

		count, err := bumpCount()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := os.WriteFile(messageFile, body, 0o600); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, "Hello %s #%d: %s\n", session, count, body)
	})

	srv := &http.Server{Handler: mux}
	log.Fatal(srv.Serve(ln))
}

func bumpCount() (int, error) {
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

func listen() (net.Listener, error) {
	if s := os.Getenv("WISP_LISTEN_FD"); s != "" {
		fd, err := strconv.Atoi(s)
		if err != nil {
			return nil, err
		}
		if err := syscall.SetNonblock(fd, true); err != nil {
			return nil, err
		}
		f := os.NewFile(uintptr(fd), "listener")
		defer f.Close()
		return net.FileListener(f)
	}
	return net.Listen("tcp", ":8080")
}
