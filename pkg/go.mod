module github.com/shreyaspachpor/syncvault/pkg

go 1.27.4

require google.golang.org/protobuf v1.36.12

require connectrpc.com/connect v1.21.1 // indirect

tool (
	connectrpc.com/connect/cmd/protoc-gen-connect-go
	google.golang.org/protobuf/cmd/protoc-gen-go
)
