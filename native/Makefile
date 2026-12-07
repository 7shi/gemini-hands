.PHONY: build build-bundled test clean

build:
	mkdir -p bin
	go build -o bin/gemini-hands ./cmd/gemini-hands

build-bundled:
	./scripts/fetch-cloudflared.sh
	mkdir -p bin
	go build -tags embed_cloudflared -o bin/gemini-hands ./cmd/gemini-hands

test:
	go test ./...

clean:
	rm -f bin/gemini-hands internal/tunnel/embedded/cloudflared.gz
