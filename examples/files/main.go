// Command files is a WASI guest that persists POST bodies in /workspace,
// returns the last value on GET, and counts requests in /tmp.
// Build with: GOOS=wasip1 GOARCH=wasm go build -o files.wasm .
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

const (
	countPath   = "/tmp/count"
	messagePath = "/workspace/message"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	count, err := nextCount()
	if err != nil {
		return err
	}
	value, err := readOrUpdateMessage()
	if err != nil {
		return err
	}
	_, err = fmt.Printf("Hello %s #%d: %s\n", os.Getenv("WISP_SESSION"), count, value)
	return err
}

func nextCount() (int, error) {
	var count int
	data, err := os.ReadFile(countPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return 0, err
		}
	} else if s := strings.TrimSpace(string(data)); s != "" {
		count, err = strconv.Atoi(s)
		if err != nil {
			return 0, fmt.Errorf("parse %s: %w", countPath, err)
		}
	}
	count++
	if err := os.WriteFile(countPath, []byte(strconv.Itoa(count)), 0o600); err != nil {
		return 0, err
	}
	return count, nil
}

func readOrUpdateMessage() ([]byte, error) {
	if os.Getenv("WISP_METHOD") == "POST" {
		body, err := io.ReadAll(os.Stdin)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(messagePath, body, 0o600); err != nil {
			return nil, err
		}
		return body, nil
	}
	value, err := os.ReadFile(messagePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return value, nil
}
