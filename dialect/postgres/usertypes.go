package postgres

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// pgx knows the types that are built into Postgres. For a parameter of another type it goes
// by the Go type of the argument, and so writes a []byte as the text of a BYTEA, \x6162. For
// CITEXT and for a domain over a text type that is a wrong value, which the server can't
// tell. So LiteORM looks such types up and registers them with each connection.

// userTypes are the OIDs of the text types of a database that aren't built in.
type userTypes struct {
	mu     sync.Mutex
	loaded time.Time     // when oids were read; zero before
	oids   []uint32      // replaced, never changed
	round  atomic.Uint64 // counts the changes of oids after a statement that may create a type
}

// userTypesAge is for how long a new connection uses the types that another one has read.
const userTypesAge = time.Minute

// userTypesQuery reads the types with the category of strings, which a domain has from the
// type it is over. The OIDs below the bound are those of the types built in.
const userTypesQuery = "SELECT oid FROM pg_catalog.pg_type WHERE typcategory = 'S' AND typtype IN ('b', 'd') AND oid >= 16384"

// roundKey is where a connection keeps the round of the types registered with it, among the
// custom data of its pgconn.PgConn.
const roundKey = "liteorm.org/dialect/postgres.userTypes"

// hook makes the connections of cfg know t.
func (t *userTypes) hook(cfg *pgxpool.Config) {
	connected := cfg.AfterConnect
	cfg.AfterConnect = func(ctx context.Context, pc *pgx.Conn) error {
		if err := t.connect(ctx, pc); err != nil {
			return err
		}
		if connected == nil {
			return nil
		}
		return connected(ctx, pc)
	}
	prepare, acquire := cfg.PrepareConn, cfg.BeforeAcquire //nolint:staticcheck // deprecated, but a program's configuration may have it
	cfg.PrepareConn = func(ctx context.Context, pc *pgx.Conn) (bool, error) {
		if pc.PgConn().CustomData()[roundKey] != t.round.Load() {
			t.register(pc)
		}
		switch {
		case prepare != nil:
			return prepare(ctx, pc)
		case acquire != nil:
			return acquire(ctx, pc), nil
		}
		return true, nil
	}
}

// connect registers the types with the new connection pc, and reads them when nobody has
// lately.
func (t *userTypes) connect(ctx context.Context, pc *pgx.Conn) error {
	t.mu.Lock()
	fresh := !t.loaded.IsZero() && time.Since(t.loaded) < userTypesAge
	t.mu.Unlock()
	if !fresh {
		oids, err := readUserTypes(ctx, pc)
		if _, refused := errors.AsType[*pgconn.PgError](err); err != nil && !refused {
			return err
		}
		// A server that only speaks the protocol of Postgres may have no such catalog.
		t.set(oids, false)
	}
	t.register(pc)
	return nil
}

// set takes oids as the types there are. changed says that open connections need them too.
func (t *userTypes) set(oids []uint32, changed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.oids, t.loaded = oids, time.Now()
	if changed {
		t.round.Add(1)
	}
}

// register makes pc know the types. One that pc knows already stays as it is, since it may
// be the program's own.
func (t *userTypes) register(pc *pgx.Conn) {
	t.mu.Lock()
	oids, round := t.oids, t.round.Load()
	t.mu.Unlock()
	m := pc.TypeMap()
	for _, oid := range oids {
		if _, known := m.TypeForOID(oid); !known {
			// The name must be no other type's, which it would replace.
			m.RegisterType(&pgtype.Type{Name: "liteorm.text." + strconv.FormatUint(uint64(oid), 10), OID: oid, Codec: userTextCodec{}})
		}
	}
	pc.PgConn().CustomData()[roundKey] = round
}

// changed reads the types again after a statement that ran on x and may have created one.
// own says that x is one connection, which goes on being used, and not a pool. The statement
// has run, so an error isn't reported: one that matters comes back with the next statement.
func (t *userTypes) changed(ctx context.Context, x pgxQuerier, own bool) {
	var on connOf
	oids, err := readUserTypes(ctx, x, &on)
	if err != nil {
		return
	}
	t.set(oids, true)
	if own && on.conn != nil {
		t.register(on.conn)
	}
}

func readUserTypes(ctx context.Context, x pgxQuerier, options ...any) ([]uint32, error) {
	rows, err := x.Query(ctx, userTypesQuery, append([]any{pgx.QueryExecModeExec}, options...)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uint32])
}

// connOf is a pgx option that notes the connection a query runs on.
type connOf struct{ conn *pgx.Conn }

func (c *connOf) RewriteQuery(_ context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	c.conn = conn
	return sql, args, nil
}

// mayCreateType reports whether the statement text may create a type of userTypes.
func mayCreateType(text string) bool {
	text = strings.ToLower(text)
	_, rest, found := strings.Cut(text, "create")
	return found && slices.ContainsFunc([]string{"extension", "domain", "type"}, func(w string) bool { return strings.Contains(rest, w) })
}

// userTextCodec is the codec of a text type that isn't built in: a []byte is its text.
// Everything else is as pgx has it for a type that it doesn't know.
type userTextCodec struct{ pgtype.TextCodec }

func (c userTextCodec) PlanEncode(m *pgtype.Map, oid uint32, format int16, value any) pgtype.EncodePlan {
	if _, ok := value.([]byte); ok {
		return c.TextCodec.PlanEncode(m, oid, format, value)
	}
	// A pointer to a []byte is a BYTEA to pgx too, and comes back here without the pointer.
	if t, ok := m.TypeForValue(value); ok && t.OID != pgtype.ByteaOID {
		return m.PlanEncode(t.OID, format, value)
	}
	return nil
}

func (userTextCodec) PlanScan(m *pgtype.Map, _ uint32, format int16, target any) pgtype.ScanPlan {
	if t, ok := m.TypeForValue(target); ok {
		return m.PlanScan(t.OID, format, target)
	}
	return nil
}
