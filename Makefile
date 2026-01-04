PROJECT_NAME := "cookbookgen"
PKG := "."
PKG_LIST := $(shell go list ${PKG}/... | grep -v /vendor/)
GO_FILES := $(shell find . -name '*.go' | grep -v /vendor/ | grep -v _test.go)
VERSION?=local

.PHONY: all dep lint vet build clean

all: build

dep: ## Get the dependencies
	@go mod download

lint: ## Lint Golang files
	@golangci-lint -c .golangci.yml run

vet: ## Run go vet
	@go vet ${PKG_LIST}

build: dep ## Build the binary file
	@env CGO_ENABLED=0 go build -o out/$(PROJECT_NAME) .

clean: ## Remove previous build
	@rm -r ./out

help: ## Display this help screen
	@grep -h -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-30s\033[0m %s\n", $$1, $$2}'