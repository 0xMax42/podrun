.PHONY: install uninstall clean build test integration-test

PREFIX  ?= /usr
BINDIR  := $(PREFIX)/bin
DESTDIR ?=
GO      ?= go
GOFMT   ?= gofmt
BASE_IMAGE ?= docker.io/library/alpine:3.24

build: dist/podrun

dist/podrun: $(wildcard *.go) go.mod VERSION Makefile
	mkdir -p dist
	CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off $(GO) build -trimpath -ldflags="-s -w" -o $@ .

test:
	@unformatted="$$($(GOFMT) -l *.go)" && test -z "$$unformatted" || { $(GOFMT) -d *.go; exit 1; }
	CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off $(GO) test ./...

integration-test: build
	sh tests/integration.sh "$(CURDIR)/dist/podrun" "$(BASE_IMAGE)"

install: build
	install -d $(DESTDIR)$(BINDIR)
	install -m 0755 dist/podrun $(DESTDIR)$(BINDIR)/podrun
	install -d $(DESTDIR)$(PREFIX)/share/doc/podrun
	install -m 0644 README.md $(DESTDIR)$(PREFIX)/share/doc/podrun/README.md

uninstall:
	rm -f $(DESTDIR)$(BINDIR)/podrun
	rm -f $(DESTDIR)$(PREFIX)/share/doc/podrun/README.md

clean:
	rm -f dist/podrun
