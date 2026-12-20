// This file makes web/ a separate Go module so that `go build ./...`, `go vet ./...` and
// `go test ./...` in the repository root stop at web/ and never compile or run Go code
// that npm packages ship inside web/node_modules (that would bypass --ignore-scripts).
module ignore
