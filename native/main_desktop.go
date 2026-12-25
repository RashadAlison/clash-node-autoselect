//go:build darwin || windows || (linux && (!cgo || !linuxservice))

package main

import (
	"fmt"
	"os"
)

func platformMain() {
	fmt.Fprintln(os.Stderr, "node-agent --demo | --stdio [--manage] | --version")
	os.Exit(2)
}
