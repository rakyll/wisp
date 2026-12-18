// Build with GOOS=wasip1 GOARCH=wasm go build -o echo.wasm .
package main

import (
	"fmt"
	"io"
	"os"
)

func main() {
	fmt.Printf("[%s] %s %s %s\n", os.Getenv("WISP_SESSION"), os.Getenv("GREETING"), os.Getenv("WISP_METHOD"), os.Getenv("WISP_PATH"))
	if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
		panic(err)
	}
}
