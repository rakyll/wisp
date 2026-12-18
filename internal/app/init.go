package app

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed example.wasm
var Example []byte

func Init(path, name string) error {
	if err := Name(name); err != nil {
		return err
	}
	module := filepath.Join(filepath.Dir(path), "hello.wasm")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	if err := create(module, Example); err != nil {
		return err
	}
	manifest := fmt.Sprintf("session: %s\nmodule: ./hello.wasm\nkind: http\n", name)
	if err := create(path, []byte(manifest)); err != nil {
		os.Remove(module)
		return err
	}
	return nil
}

func create(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}
