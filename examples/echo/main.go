// Command echo is a WASI guest that prints request metadata and echoes stdin.
// Build with: GOOS=wasip1 GOARCH=wasm go build -o echo.wasm .
package main

import (
	"fmt"
	"io"
	"os"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	_, err := fmt.Printf("[%s] %s %s %s\n",
		os.Getenv("WISP_SESSION"),
		os.Getenv("GREETING"),
		os.Getenv("WISP_METHOD"),
		os.Getenv("WISP_PATH"),
	)
	if err != nil {
		return err
	}
	_, err = io.Copy(os.Stdout, os.Stdin)
	return err
}
