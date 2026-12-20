.PHONY: build test install hooks vet

build:
	go build -o bin/muninn ./cmd/muninn

test:
	go test ./...

vet:
	go vet ./...

install:
	mkdir -p $(HOME)/.local/bin
	go build -o $(HOME)/.local/bin/muninn ./cmd/muninn

hooks:
	ln -sf ../../scripts/check-private.sh .git/hooks/pre-commit
	chmod +x scripts/check-private.sh
