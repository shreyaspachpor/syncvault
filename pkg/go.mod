module github.com/shreyaspachpor/syncvault/pkg

go 1.27.4

require (
	github.com/zeebo/blake3 v0.2.4
	golang.org/x/crypto v0.60.0
	google.golang.org/protobuf v1.36.12
)

require (
	connectrpc.com/connect v1.21.1 // indirect
	github.com/klauspost/cpuid/v2 v2.0.12 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

tool (
	connectrpc.com/connect/cmd/protoc-gen-connect-go
	google.golang.org/protobuf/cmd/protoc-gen-go
)
