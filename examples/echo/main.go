// Echo returns request metadata and echoes the request body on all listening ports.
package main

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func main() {
	lns, err := listeners()
	if err != nil {
		log.Fatal(err)
	}

	session := os.Getenv("WISP_SESSION")
	greeting := os.Getenv("GREETING")

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%s %s", r.Method, r.URL.Path)
		fmt.Fprintf(w, "[%s] %s %s %s\n", session, greeting, r.Method, r.URL.Path)
		if _, err := io.Copy(w, r.Body); err != nil {
			log.Printf("echo: %v", err)
		}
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
