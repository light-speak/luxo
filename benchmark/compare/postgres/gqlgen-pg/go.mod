module luxo-benchmark-gqlgen

go 1.27.1

require (
	connectrpc.com/connect v1.21.0
	github.com/99designs/gqlgen v0.17.97
	github.com/jackc/pgx/v5 v5.10.0
	github.com/vektah/gqlparser/v2 v2.5.63
	github.com/vikstrous/dataloadgen v0.0.10
	google.golang.org/protobuf v1.36.12
	luxo-benchmark-contract v0.0.0
)

require (
	github.com/agnivade/levenshtein v1.2.1 // indirect
	github.com/coder/websocket v1.8.15 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/goccy/go-yaml v1.19.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/hashicorp/golang-lru/v2 v2.0.7 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	github.com/sosodev/duration v1.4.0 // indirect
	github.com/urfave/cli/v3 v3.14.0 // indirect
	go.opentelemetry.io/otel v1.11.1 // indirect
	go.opentelemetry.io/otel/trace v1.11.1 // indirect
	golang.org/x/mod v0.42.0 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/text v0.43.0 // indirect
	golang.org/x/tools v0.52.0 // indirect
)

replace luxo-benchmark-contract => ../contract

tool github.com/99designs/gqlgen
