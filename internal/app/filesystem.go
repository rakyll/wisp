package app

import (
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
)

// A nil Persistent uses durable storage. The pointer distinguishes omission
// from an explicit request for a workspace tied to the runner's lifetime.
type Filesystem struct {
	Size       string            `json:"size,omitempty" yaml:"size"`
	Persistent *bool             `json:"persistent,omitempty" yaml:"persistent"`
	AccessMode string            `json:"accessMode,omitempty" yaml:"accessMode"`
	Assets     map[string]string `json:"assets,omitempty" yaml:"assets"`
}

func (f Filesystem) Durable() bool { return f.Persistent == nil || *f.Persistent }
func (f Filesystem) Capacity() string {
	if f.Size == "" {
		return "1Gi"
	}
	return f.Size
}
func (f Filesystem) Mode() string {
	if f.AccessMode == "" {
		return "ReadWriteOnce"
	}
	return f.AccessMode
}

var sizeRE = regexp.MustCompile("^([1-9][0-9]{0,11})(Ki|Mi|Gi|Ti)?$")

func (f Filesystem) Bytes() (int64, error) {
	m := sizeRE.FindStringSubmatch(f.Capacity())
	if m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		factor := map[string]int64{"": 1, "Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40}[m[2]]
		if n <= (1<<50)/factor {
			return n * factor, nil
		}
	}
	return 0, fmt.Errorf("invalid filesystem size %q (use bytes, Ki, Mi, Gi or Ti up to 1024Ti)", f.Size)
}

func (f Filesystem) validate() error {
	if _, err := f.Bytes(); err != nil {
		return err
	}
	if f.Mode() != "ReadWriteOnce" && f.Mode() != "ReadWriteOncePod" {
		return fmt.Errorf("unsupported filesystem accessMode %q", f.Mode())
	}
	for name := range f.Assets {
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\\x00") {
			return fmt.Errorf("invalid asset path %q", name)
		}
		for i, c := range name {
			if c == '/' {
				if _, ok := f.Assets[name[:i]]; ok {
					return fmt.Errorf("asset %q is also a directory", name[:i])
				}
			}
		}
	}
	return nil
}
