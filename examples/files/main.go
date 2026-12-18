// A WASI guest that persists POST bodies, returns the last value on GET,
// and counts requests separately in runner-local scratch space.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func main() {
	prefix, err := os.ReadFile("/assets/greeting")
	check(err)
	previous, err := os.ReadFile("/tmp/count")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		panic(err)
	}
	count, _ := strconv.Atoi(string(previous))
	count++
	check(os.WriteFile("/tmp/count", []byte(strconv.Itoa(count)), 0600))
	const filename = "/workspace/message"
	if os.Getenv("WISP_METHOD") == "POST" {
		body, err := io.ReadAll(os.Stdin)
		check(err)
		check(os.WriteFile(filename, body, 0600))
	}
	value, err := os.ReadFile(filename)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		panic(err)
	}
	fmt.Printf("%s %s #%d: %s\n", prefix, os.Getenv("WISP_SESSION"), count, value)
}
