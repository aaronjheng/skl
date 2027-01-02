set dotenv-load

bump-deps:
    go get -u ./...
    go mod tidy

lint:
    golangci-lint run --allow-parallel-runners ./...

lint-with-fix:
    golangci-lint run --allow-parallel-runners --fix ./...

test:
    go test ./...

e2e:
    go test ./test/e2e/

build:
    go build -o skl ./cmd/skl/

install:
    go install github.com/aaronjheng/skl/cmd/skl@$(git ls-remote https://github.com/aaronjheng/skl.git refs/heads/master | cut -f1)
