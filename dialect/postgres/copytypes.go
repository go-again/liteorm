package postgres

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"liteorm.org/internal/unsupported"
)

// A COPY sends each value in the binary form of its column's type. For a type that pgx
// doesn't know it goes by the Go type of the value and sends, say, the text of a string,
// whose bytes the server then takes for that form: a MONEY of another amount, or an error
// about the format. An INSERT sends the text as text.

// checkCopyTypes returns an error that matches liteorm.ErrUnsupported when a COPY can't
// write to columns of table because of their types.
func (s source) checkCopyTypes(ctx context.Context, table string, columns []string) error {
	var text strings.Builder
	for i, c := range columns {
		text.WriteString([]string{"SELECT ", ", "}[min(i, 1)] + pgx.Identifier{c}.Sanitize())
	}
	text.WriteString(" FROM " + pgx.Identifier{table}.Sanitize())
	unknown := map[uint32]string{} // a column with each type
	var oids []string
	err := s.src.withConn(ctx, func(ctx context.Context, c *pgx.Conn) error {
		// Only described and never run, as the COPY itself does: a role may write to a table
		// that it can't read. Without a name, since a statement that is kept would fail once
		// after a column changed its type.
		desc, err := c.Prepare(ctx, "", text.String())
		if err != nil {
			return err
		}
		for i, f := range desc.Fields {
			t, known := c.TypeMap().TypeForOID(f.DataTypeOID)
			if known && t.Codec.FormatSupported(pgtype.BinaryFormatCode) {
				continue
			}
			if _, noted := unknown[f.DataTypeOID]; !noted {
				unknown[f.DataTypeOID] = columns[i]
				oids = append(oids, strconv.FormatUint(uint64(f.DataTypeOID), 10))
			}
		}
		return nil
	})
	if err != nil || len(oids) == 0 {
		return err
	}
	// The binary form of an enum and of a string type is its text.
	rows, err := s.src.Query(ctx, "SELECT oid, pg_catalog.format_type(oid, NULL) FROM pg_catalog.pg_type WHERE oid = ANY($1::oid[]) AND typtype <> 'e' AND typcategory <> 'S'",
		"{"+strings.Join(oids, ",")+"}")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var oid uint32
		var name string
		if err := rows.Scan(&oid, &name); err != nil {
			return err
		}
		return unsupported.Mark(fmt.Errorf("postgres: COPY can't write the type %s of the column %q", name, unknown[oid]))
	}
	return rows.Err()
}
