.NOTPARALLEL:
VALAC ?= valac
VFLAGS ?= -X -O2 -X -w
ifneq (,$(findstring glibc,$(shell getconf GNU_LIBC_VERSION 2>/dev/null)))
VFLAGS += -D GLIBC
endif
.PHONY: all clean
all: node-ui node-tray

node-ui-resources.c: node-ui.gresource.xml node-ui.css node-autoselect.svg
	glib-compile-resources --generate-source --target=$@ $<

node-ui: ui.vala regions.vala pool.vala pool_picker.vala probes.vala protocol.vala memory.vala node-ui-resources.c
	$(VALAC) $(VFLAGS) --pkg gtk+-3.0 --pkg gio-unix-2.0 --pkg json-glib-1.0 --pkg posix -o $@ $^

node-tray: tray.vala memory.vala
	$(VALAC) $(VFLAGS) --pkg gio-2.0 -o $@ $^

clean:
	$(RM) node-ui node-tray node-ui-resources.c

# File arguments allow the copied desktop tree to build without a go.mod.
# Use a separate target so building the release never installs test tools.
.PHONY: bench
bench:
	test -n "$(BENCH_BIN)"
	GOWORK=off GOTOOLCHAIN=local GOPROXY=off CGO_ENABLED=1 go test -c -tags desktopbench -o "$(BENCH_BIN)" $(wildcard bench/*.go)
