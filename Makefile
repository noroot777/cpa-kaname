PLUGIN := cpa-kaname
VERSION ?= 0.1.0
PKG := ./cmd/cpa-kaname
DIST := dist
WEB := web
EMBED_INDEX := internal/plugin/web/dist/index.html
LDFLAGS := -X cpa-kaname/internal/plugin.Version=$(VERSION)

.PHONY: test test-go test-web web-build build-linux-amd64 build-linux-arm64 build-linux docker-build-linux-amd64 clean

test: test-go test-web

test-go:
	go test -v ./...

test-web:
	cd $(WEB) && npm test

web-build:
	cd $(WEB) && npm install && VITE_HOSTED=1 npm run build
	cp $(WEB)/dist/index.html $(EMBED_INDEX)

build-linux-amd64: web-build
	mkdir -p $(DIST)
	GOOS=linux GOARCH=amd64 CGO_ENABLED=1 go build -buildvcs=false -ldflags "$(LDFLAGS)" -tags cshared -buildmode=c-shared -o $(DIST)/$(PLUGIN).so $(PKG)

build-linux-arm64: web-build
	mkdir -p $(DIST)
	GOOS=linux GOARCH=arm64 CGO_ENABLED=1 go build -buildvcs=false -ldflags "$(LDFLAGS)" -tags cshared -buildmode=c-shared -o $(DIST)/$(PLUGIN)_linux_arm64.so $(PKG)

build-linux: build-linux-amd64 build-linux-arm64

docker-build-linux-amd64: web-build
	mkdir -p $(DIST)
	docker build --platform linux/amd64 --build-arg VERSION=$(VERSION) -f Dockerfile.build -o type=local,dest=$(DIST) .

clean:
	rm -rf $(DIST)
