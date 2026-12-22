package conformance

// BackendID identifies the liteorm backend a scenario runs on, for the
// per-backend expectations no dialect Feature flag describes (a catalog query,
// a server setting, a storage precision). Its values are the names the
// LITEORM_DIALECT variable takes; a MariaDB server runs on [BackendMySQL].
type BackendID string

// The backends the suites run against.
const (
	BackendSQLite   BackendID = "sqlite"
	BackendPostgres BackendID = "postgres"
	BackendMySQL    BackendID = "mysql"
	BackendMSSQL    BackendID = "mssql"
)
