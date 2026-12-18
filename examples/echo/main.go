// Echo returns request metadata and echoes the request body.
package main

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"syscall"
)

func main() {
	ln, err := listen()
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
	log.Fatal(srv.Serve(ln))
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
