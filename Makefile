.PHONY: build test lint check dev clean

# Static binary; the version is stamped from git, so build from a checkout.
build:
	CGO_ENABLED=0 go build -buildvcs=true -o gh-notifier .

test:
	go test ./...

lint:
	golangci-lint run ./...

# What to run before committing.
check: test lint

# Needs GHN_GITHUB_TOKEN in the environment.
dev:
	go run ./cmd/devserver

clean:
	rm -f gh-notifier
