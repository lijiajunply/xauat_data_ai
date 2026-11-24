GO ?= go
AIR_VERSION ?= v1.67.4
BINARY := bin/xauat_data_ai

.PHONY: run dev build test test-race vet package clean

run:
	$(GO) run .

dev:
	$(GO) run github.com/air-verse/air@$(AIR_VERSION) -c .air.toml

build:
	$(GO) build -trimpath -buildvcs=false -o $(BINARY) .

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

package:
	./build.sh

clean:
	rm -rf bin tmp/air
