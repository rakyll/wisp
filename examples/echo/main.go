// Echo returns request metadata and echoes the request body on the "http" port.
// If a "health" port is also configured, it serves "ok" there.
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
	ln, err := listen("http", ":8080")
	if err != nil {
		log.Fatal(err)
	}

	if healthLn, err := listenFD("health"); err != nil {
		log.Fatal(err)
	} else if healthLn != nil {
		healthMux := http.NewServeMux()
		healthMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintln(w, "ok")
		})
		healthSrv := &http.Server{Handler: healthMux}
		go func() { log.Fatal(healthSrv.Serve(healthLn)) }()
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

func listen(name, fallbackAddr string) (net.Listener, error) {
	ln, err := listenFD(name)
	if err != nil || ln != nil {
		return ln, err
	}
	return net.Listen("tcp", fallbackAddr)
}

func listenFD(name string) (net.Listener, error) {
	key := "WISP_PORT_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_FD"
	raw := os.Getenv(key)
	if raw == "" {
		return nil, nil
	}
	fd, err := strconv.Atoi(raw)
	if err != nil {
		return nil, err
	}
	if err := syscall.SetNonblock(fd, true); err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	return net.FileListener(f)
}
