# Tools

Edit X:gokopiafp/\+Errors: 1,$d
X:gokopiafp/.*\.go: w
make test

{go test -covermode=count -coverprofile=count.out ./...}
go tool cover -html=count.out


# Overview

See documents/design.md
