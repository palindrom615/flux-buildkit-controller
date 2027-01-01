IMG ?= ghcr.io/palindrom615/flux-buildkit-controller:latest

.PHONY: fmt vet test build docker-build

fmt:
	go fmt ./...

vet:
	go vet ./...

test: fmt vet
	go test -race -v ./...

build: fmt vet
	go build -o bin/manager ./cmd/manager

docker-build:
	docker build -t $(IMG) .
