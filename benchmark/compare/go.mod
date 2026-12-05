module luxo-benchmark

go 1.27.4

require (
	github.com/ebitengine/purego v0.10.1 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/pgx/v5 v5.13.0 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/rogpeppe/go-internal v1.16.0 // indirect
	github.com/shopspring/decimal v1.5.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260706201446-f0a921348800 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
	nhooyr.io/websocket v1.8.17 // indirect
)

replace github.com/light-speak/luxo => ../../luxo

replace github.com/light-speak/luxo/pkg/lux/pg => ../../luxo/pkg/lux/pg

require (
	connectrpc.com/connect v1.21.0
	github.com/light-speak/luxo v1.0.0-beta.1
	github.com/light-speak/luxo/pkg/lux/pg v1.0.0-beta.1
	golang.org/x/net v0.63.0
	google.golang.org/grpc v1.84.0
	google.golang.org/protobuf v1.36.12
	luxo-benchmark-contract v0.0.0
)

replace luxo-benchmark-contract => ../contract
