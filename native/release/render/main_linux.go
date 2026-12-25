// Command render prepares launchers for the package and the verification directory.
package main

import (
	"fmt"
	"os"

	"clash-node-autoselect/native/release"
)

func main() {
	if err := release.Prepare(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
