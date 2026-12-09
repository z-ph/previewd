// Command previewd runs pull-request preview environments on a single Docker
// host. It is the only place that reads configuration files, flags and
// environment variables.
package main

import (
	"fmt"
	"os"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	fmt.Fprintln(os.Stderr, "usage: previewd version")
	os.Exit(2)
}
