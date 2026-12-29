package main

import (
	"fmt"
	"io"
	"runtime"
)

var version = "dev"
var commit = "unknown"

func writeVersion(w io.Writer) error {
	_, err := fmt.Fprintf(
		w,
		"trace %s\ncommit: %s\nGo: %s\nplatform: %s/%s\n",
		version,
		commit,
		runtime.Version(),
		runtime.GOOS,
		runtime.GOARCH,
	)

	return err
}
