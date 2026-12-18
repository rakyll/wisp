package app

import (
	"fmt"
	"regexp"
	"strconv"
)

// A nil Persistent uses durable storage. The pointer distinguishes omission
// from an explicit request for a workspace tied to the runner's lifetime.
type Filesystem struct {
	Size       string `json:"size,omitempty" yaml:"size"`
	Persistent *bool  `json:"persistent,omitempty" yaml:"persistent"`
	AccessMode string `json:"accessMode,omitempty" yaml:"accessMode"`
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
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			var factor int64 = 1
			switch m[2] {
			case "Ki":
				factor = 1 << 10
			case "Mi":
				factor = 1 << 20
			case "Gi":
				factor = 1 << 30
			case "Ti":
				factor = 1 << 40
			}
			if n <= (1<<50)/factor {
				return n * factor, nil
			}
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
	return nil
}
