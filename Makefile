BINARY ?= gptweb2api
DIST_DIR ?= dist

.PHONY: test vet check build smoke clean docker-build

test:
	go test ./...

vet:
	go vet ./...

check: test vet build

build:
	mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o $(DIST_DIR)/$(BINARY) ./cmd/gptweb2api

smoke:
	go run ./cmd/gptweb2api-smoke

clean:
	rm -rf $(DIST_DIR)

docker-build:
	docker build -t gptweb2api:local .
