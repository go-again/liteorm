// Package plugin holds the Go types of the sqlc plugin protocol: sqlc sends a
// [GenerateRequest] (settings, catalog and parsed queries) to a process plugin
// on stdin and reads a [GenerateResponse] (the generated files) from its
// stdout. sqlc-gen-liteorm decodes the request and encodes the response with
// these types.
//
// codegen.proto is sqlc's plugin protocol definition, vendored with its MIT
// licence notice; codegen.pb.go is generated from it by protoc-gen-go and must
// not be edited by hand.
package plugin

//go:generate go run github.com/bufbuild/buf/cmd/buf@v1.76.0 generate .. --template buf.gen.yaml
