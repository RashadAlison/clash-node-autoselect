//go:build linux && cgo && desktopbench

// Xvfb supplies a 24-bit TrueColor screen. GIO exports only the registration
// method that the tray needs, on the disposable session bus.
package bench

/*
#cgo pkg-config: x11 gio-2.0
#include <X11/Xlib.h>
#include <X11/Xutil.h>
#include <gio/gio.h>
#include <glib/gstdio.h>
#include <sys/syscall.h>
#include <unistd.h>

static int pixels(unsigned char *out, int w, int h) {
    Display *d = XOpenDisplay(NULL);
    if (!d) return 0;
    XImage *im = XGetImage(d, DefaultRootWindow(d), 0, 0, w, h, AllPlanes, ZPixmap);
    int ok = im && im->red_mask == 0xff0000 && im->green_mask == 0xff00 && im->blue_mask == 0xff;
    if (ok) {
        for (int y = 0; y < h; y++)
            for (int x = 0; x < w; x++) {
                unsigned long pixel = XGetPixel(im, x, y);
                *out++ = pixel >> 16;
                *out++ = pixel >> 8;
                *out++ = pixel;
                *out++ = 255;
            }
    }
    if (im) XDestroyImage(im);
    XCloseDisplay(d);
    return ok;
}

static void registered(GDBusConnection *conn, const char *sender, const char *path,
                       const char *iface, const char *method, GVariant *args,
                       GDBusMethodInvocation *call, gpointer unused) {
    const gchar *name;
    g_variant_get(args, "(&s)", &name);
    if (!g_str_equal(name, "org.clashnode.Tray"))
        g_error("unexpected status item");
    if (g_unlink("reject-once") == 0) {
        g_dbus_method_invocation_return_dbus_error(call, "org.test.NotReady", "watcher not ready");
        return;
    }
    if (!g_file_set_contents("seen", "", 0, NULL))
        g_error("cannot record registration");
    g_dbus_method_invocation_return_value(call, NULL);
}

static void watch(void) {
    static const GDBusInterfaceVTable methods = { .method_call = registered };
    GDBusNodeInfo *info = g_dbus_node_info_new_for_xml(
        "<node><interface name='org.kde.StatusNotifierWatcher'>"
        "<method name='RegisterStatusNotifierItem'><arg type='s' direction='in'/></method>"
        "</interface></node>", NULL);
    GDBusConnection *bus = g_bus_get_sync(G_BUS_TYPE_SESSION, NULL, NULL);
    if (!bus || !info || !g_dbus_connection_register_object(bus, "/StatusNotifierWatcher",
            info->interfaces[0], &methods, NULL, NULL, NULL))
        g_error("cannot export test watcher");
    g_bus_own_name_on_connection(bus, "org.kde.StatusNotifierWatcher",
        G_BUS_NAME_OWNER_FLAGS_DO_NOT_QUEUE, NULL, NULL, NULL, NULL);
    g_main_loop_run(g_main_loop_new(NULL, FALSE));
}

static int open_pid(int pid) { return syscall(SYS_pidfd_open, pid, 0); }
static int signal_pid(int fd, int sig) { return syscall(SYS_pidfd_send_signal, fd, sig, NULL, 0); }
static long hz(void) { return sysconf(_SC_CLK_TCK); }
*/
import "C"

import (
	"image"
	"syscall"
	"unsafe"
)

func grab(w, h int) *image.RGBA {
	frame := image.NewRGBA(image.Rect(0, 0, w, h))
	if C.pixels((*C.uchar)(unsafe.Pointer(&frame.Pix[0])), C.int(w), C.int(h)) == 0 {
		return nil
	}
	return frame
}

func runWatcher()             { C.watch() }
func ticksPerSecond() float64 { return float64(C.hz()) }

// Open the pidfd before verifying /proc so PID reuse cannot redirect a signal.
func openPID(pid int) (int, error) {
	fd, err := C.open_pid(C.int(pid))
	if fd < 0 {
		return -1, err
	}
	return int(fd), nil
}

func signalPID(fd int, sig syscall.Signal) error {
	if rc, err := C.signal_pid(C.int(fd), C.int(sig)); rc < 0 {
		return err
	}
	return nil
}
