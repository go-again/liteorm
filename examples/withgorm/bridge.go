package main

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	gormpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormsqlite "gosqlite.org/gorm"
	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
)

// openGORM returns a GORM handle on the pool of db, so that a transaction either of them
// begins has the settings of LiteORM's connections. MySQL and SQL Server take the same
// two lines as SQLite, with mysql.SQLDB or mssql.SQLDB and GORM's driver for them.
func openGORM(db *liteorm.DB) (*gorm.DB, error) {
	if pool, ok := postgres.Pool(db); ok {
		conn := pgPool{stdlib.OpenDBFromPool(pool)}
		return gorm.Open(gormpostgres.New(gormpostgres.Config{Conn: conn}), &gorm.Config{})
	}
	sqlDB, ok := sqlite.SQLDB(db)
	if !ok {
		return nil, fmt.Errorf("no GORM driver for %s", db.Dialect().Name())
	}
	return gorm.Open(&gormsqlite.Dialector{Conn: sqlDB}, &gorm.Config{})
}

// lite returns the transaction that tx is in as one of db.
func lite(db *liteorm.DB, tx *gorm.DB) (*liteorm.BoundTx, error) {
	switch conn := tx.Statement.ConnPool.(type) {
	case *sql.Tx:
		return sqlite.WrapTx(db, conn)
	case *pgTx:
		return postgres.WrapTx(db, conn.tx)
	default:
		return nil, fmt.Errorf("%T is no transaction", conn)
	}
}

// pgPool is what GORM needs on Postgres only, where it works through database/sql and
// LiteORM on pgx: a pool whose transactions are begun with pgx, on the connection that
// GORM goes on using.
type pgPool struct{ *sql.DB }

// GetDBConn is what GORM's DB method returns. Leave the limits of that *sql.DB alone: the
// connections belong to LiteORM's pool.
func (p pgPool) GetDBConn() (*sql.DB, error) { return p.DB, nil }

func (p pgPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	if opts != nil && *opts != (sql.TxOptions{}) {
		return nil, fmt.Errorf("begin with %+v: map the options you use to pgx.TxOptions", *opts)
	}
	conn, err := p.Conn(ctx)
	if err != nil {
		return nil, err
	}
	t := &pgTx{ConnPool: conn, conn: conn, ctx: ctx}
	err = conn.Raw(func(driverConn any) error {
		t.tx, err = driverConn.(*stdlib.Conn).Conn().BeginTx(ctx, pgx.TxOptions{})
		return err
	})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return t, nil
}

// pgTx embeds the interface rather than the *sql.Conn, whose BeginTx would make GORM
// begin a transaction in this one for every write.
type pgTx struct {
	gorm.ConnPool
	conn *sql.Conn
	ctx  context.Context
	tx   pgx.Tx
}

func (t *pgTx) Commit() error {
	defer t.conn.Close()
	return t.tx.Commit(t.ctx)
}

func (t *pgTx) Rollback() error {
	defer t.conn.Close()
	return t.tx.Rollback(context.WithoutCancel(t.ctx))
}
