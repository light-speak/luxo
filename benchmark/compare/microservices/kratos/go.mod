module luxo-benchmark/microservices/kratos

go 1.27.4

require (
	github.com/go-kratos/kratos/v3 v3.0.0
	google.golang.org/grpc v1.84.0
	google.golang.org/protobuf v1.36.12
	luxo-benchmark v0.0.0
)

require (
	github.com/go-playground/form/v4 v4.3.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	golang.org/x/net v0.63.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260706201446-f0a921348800 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace luxo-benchmark => ../..
