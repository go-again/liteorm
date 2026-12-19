module liteorm.org/cmd/sqlc-gen-liteorm

go 1.26.0

require (
	google.golang.org/protobuf v1.36.12
	liteorm.org/gen v0.14.0
)

require liteorm.org v0.14.0 // indirect

replace liteorm.org/gen => ../../gen

replace liteorm.org => ../..
