//go:build darwin || windows

package backend

import (
	"clash-node-autoselect/native/internal/localfile"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
)

// RunDesktop serves a per-user tray or menu bar process over inherited pipes.
// A front end never supplies paths, credentials or controller operations.
func RunDesktop(ctx context.Context, manage bool, in io.Reader, out io.Writer) error {
	root, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(root) || os.Geteuid() == 0 {
		return authFailed
	}
	dir := filepath.Join(root, "clash-node-autoselect")
	if !localfile.PrivateDir(dir) {
		return authFailed
	}
	c, err := desktopConfig(dir)
	if err != nil {
		return err
	}
	m := newMihomo(c, !manage)
	defer m.close()
	m.credential = func() (string, error) { return privateKey(c.Clash) }
	if _, err = m.credential(); err != nil {
		return err
	}
	a := Agent{line: &lineHealth{}, c: c, m: m, online: desktopOnline, store: newMemoryHistory(), readOnly: !manage}
	return a.desktopSession(ctx, m, in, out)
}

// Ask the kernel to select a route to a documentation-only address. A UDP
// connect without a write performs no probe. An unrelated virtual adapter
// remaining up while the default route is gone must not count as an uplink.
func desktopOnline() bool {
	route, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 9})
	if err != nil {
		return false
	}
	source := route.LocalAddr().(*net.UDPAddr).IP
	route.Close()
	if !source.IsGlobalUnicast() {
		return false
	}
	links, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, link := range links {
		if link.Flags&net.FlagUp == 0 || link.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 || len(link.HardwareAddr) == 0 {
			continue
		}
		addrs, err := link.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			if ip, ok := addr.(*net.IPNet); ok && ip.IP.Equal(source) {
				return true
			}
		}
	}
	return false
}
