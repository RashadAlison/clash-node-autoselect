//go:build linux && cgo && linuxservice

package main

import "clash-node-autoselect/native/backend"

func platformMain() { backend.LinuxMain() }
