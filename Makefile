PREFIX ?= /usr/local
DESTDIR ?=
BINDIR = $(PREFIX)/bin
DATADIR = $(PREFIX)/share

.PHONY: build install uninstall

build:
	go build -trimpath -o target/go/hush .

# The desktop entry gets the binary's absolute path, so it works even if $(BINDIR)
# isn't on the desktop session's PATH (as with ~/.local/bin).
install:
	install -Dm755 target/go/hush $(DESTDIR)$(BINDIR)/hush
	install -dm755 $(DESTDIR)$(DATADIR)/applications
	sed 's|^Exec=hush|Exec=$(BINDIR)/hush|' rip.alfred.hush.desktop > $(DESTDIR)$(DATADIR)/applications/rip.alfred.hush.desktop
	install -Dm644 assets/icon.svg $(DESTDIR)$(DATADIR)/icons/hicolor/scalable/apps/rip.alfred.hush.svg

uninstall:
	rm -f $(DESTDIR)$(BINDIR)/hush \
		$(DESTDIR)$(DATADIR)/applications/rip.alfred.hush.desktop \
		$(DESTDIR)$(DATADIR)/icons/hicolor/scalable/apps/rip.alfred.hush.svg
