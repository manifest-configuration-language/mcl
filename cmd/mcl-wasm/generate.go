package main

//go:generate go tool go-jsonschema --only-models --package wasmprotocol --min-sized-ints --capitalization ID --output ../../internal/wasmprotocol/protocol.go protocol.schema.json
