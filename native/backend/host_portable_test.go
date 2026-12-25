//go:build !linux || !cgo || !linuxservice

package backend

import "testing"

func testHistory(*testing.T, string) history { return newMemoryHistory() }
