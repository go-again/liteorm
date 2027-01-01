// Package lob streams large-object content for liteorm models whose fields are
// orm.LOB, backed by the sibling driver's gosqlite.org/blobstore engine. The
// model row stores only an object id (an INTEGER column); the bytes are read and
// written out-of-band as io.ReaderAt/io.WriterAt, never materialized with the row.
//
// It is SQLite-specific: every helper takes the *liteorm.DB opened by
// liteorm.org/dialect/sqlite and returns [sqlite.ErrUnsupportedSession] for any
// other dialect and for a transaction handle, because content I/O runs on its
// own pooled connection. InTx runs row and content writes in one transaction.
// Importing this package registers the AutoMigrate provisioner for orm.LOB
// fields, so a model with a LOB field provisions its content store on
// AutoMigrate just as a search index provisions its sidecar.
package lob

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"weak"

	gosqlite "gosqlite.org"
	"gosqlite.org/blobstore"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/internal/remote"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// ErrNotAllocated is returned by OpenReader/Size for a LOB field that has never been
// written, so no content object exists yet. Treat it as empty content.
var ErrNotAllocated = errors.New("lob: field has no content object yet")

func init() { orm.RegisterLOBProvisioner(provision) }

// provision creates (idempotently) the object store backing one LOB column. It is
// the AutoMigrate hook registered with orm; applications do not call it.
func provision(ctx context.Context, sess liteorm.Session, store string, opts orm.LOBProvisionOptions) error {
	if db, ok := remote.DB(sess); ok {
		// Remote: provision the server-side store WITH the field's options (chunk
		// size, compression, dedup), so objects created in it honor them — the
		// server opens the store per those options and caches it.
		return withBlob(ctx, db, func(bc blobConn) error {
			return bc.BlobProvision(ctx, store, opts.ChunkSize, compressName(opts.Compression), opts.Dedup)
		})
	}
	l, ok := localOf(sess)
	if !ok {
		return sqlite.ErrUnsupportedSession
	}
	_, err := l.store(store, opts.ChunkSize, opts.Compression, opts.Dedup)
	return err
}

// local is a session resolved to a database opened in-process by
// dialect/sqlite: the handle the store cache is keyed by, and its gosqlite
// database.
type local struct {
	db *liteorm.DB
	g  *gosqlite.DB
}

// localOf resolves sess to a local SQLite handle. It reports false for any other
// backend, a remote session, and a transaction handle.
func localOf(sess liteorm.Session) (local, bool) {
	db, ok := sess.(*liteorm.DB)
	if !ok {
		return local{}, false
	}
	g, ok := sqlite.Native(db)
	if !ok {
		return local{}, false
	}
	return local{db: db, g: g}, true
}

// storeCache memoizes opened Stores per handle and store name, so repeated
// OpenWriter/OpenReader calls don't re-run blobstore's idempotent CREATE TABLE on every
// access. A Store is safe for concurrent use and doesn't own the database, so
// caching it is sound. The cache is keyed by a weak pointer to the *liteorm.DB,
// which no Store references, so it never keeps a handle alive: once the handle
// is collected, a cleanup removes its stores (and with them the last reference
// to its gosqlite database).
var storeCache sync.Map // map[weak.Pointer[liteorm.DB]]*handleStores

// handleStores is one handle's opened stores, by name.
type handleStores struct {
	mu     sync.Mutex
	byName map[string]*blobstore.Store
}

func storesOf(db *liteorm.DB) *handleStores {
	key := weak.Make(db)
	if v, ok := storeCache.Load(key); ok {
		return v.(*handleStores)
	}
	v, loaded := storeCache.LoadOrStore(key, &handleStores{byName: map[string]*blobstore.Store{}})
	if !loaded {
		runtime.AddCleanup(db, func(k weak.Pointer[liteorm.DB]) { storeCache.Delete(k) }, key)
	}
	return v.(*handleStores)
}

// store returns the (cached) Store for name, opening it (which idempotently
// creates the backing tables) on first use. chunkSize and compression come from
// the column's resolved orm.LOBField; they configure the Store that allocates new
// objects (both are frozen per object at Create), so a Writer that may allocate
// must open with them. A store name maps to exactly one column, so caching by
// name is sound.
func (l local) store(name string, chunkSize int, compression orm.Compression, dedup bool) (*blobstore.Store, error) {
	hs := storesOf(l.db)
	hs.mu.Lock()
	defer hs.mu.Unlock()
	if st, ok := hs.byName[name]; ok {
		return st, nil
	}
	var opts []blobstore.Option
	if chunkSize > 0 {
		opts = append(opts, blobstore.WithChunkSize(chunkSize))
	}
	if compression != orm.CompressionNone {
		opts = append(opts, blobstore.WithCompression(toBlobstoreCompression(compression)))
	}
	if dedup {
		opts = append(opts, blobstore.WithDedup())
	}
	st, err := blobstore.Open(l.g, name, opts...)
	if err != nil {
		return nil, err
	}
	hs.byName[name] = st
	return st, nil
}

// storeForField is store with the options taken from a resolved field binding.
func (l local) storeForField(b binding) (*blobstore.Store, error) {
	return l.store(b.store, b.lf.ChunkSize, b.lf.Compression, b.lf.Dedup)
}

// blobstoreLevels maps each orm.Compression, by index, to the blobstore engine's
// level. It is the one table the conversions in both directions and the remote
// wire token (see compressName) read.
var blobstoreLevels = [...]blobstore.Compression{
	orm.CompressionNone:    blobstore.CompressionNone,
	orm.CompressionFastest: blobstore.CompressionFastest,
	orm.CompressionFast:    blobstore.CompressionFast,
	orm.CompressionDefault: blobstore.CompressionDefault,
	orm.CompressionBetter:  blobstore.CompressionBetter,
	orm.CompressionBest:    blobstore.CompressionBest,
}

// knownCompression reports whether c is one of the orm levels.
func knownCompression(c orm.Compression) bool { return c >= 0 && int(c) < len(blobstoreLevels) }

// toBlobstoreCompression maps the backend-neutral orm.Compression onto the
// blobstore engine's level; a value outside the set stores raw.
func toBlobstoreCompression(c orm.Compression) blobstore.Compression {
	if !knownCompression(c) {
		return blobstore.CompressionNone
	}
	return blobstoreLevels[c]
}

// fromBlobstoreCompression is the inverse of toBlobstoreCompression.
func fromBlobstoreCompression(c blobstore.Compression) orm.Compression {
	if i := slices.Index(blobstoreLevels[:], c); i >= 0 {
		return orm.Compression(i)
	}
	return orm.CompressionNone
}

// compressName is the wire token the server's blob/provision op takes for c:
// the level's name, or "" (the server default, raw) for none and for a value
// outside the set.
func compressName(c orm.Compression) string {
	if c == orm.CompressionNone || !knownCompression(c) {
		return ""
	}
	return c.String()
}

// binding is the resolved mapping from a model's LOB field to its store and the
// row's primary key (used to persist a newly allocated object id back).
type binding struct {
	table   string
	store   string
	lf      orm.LOBField
	pkCol   string
	pkIndex []int
}

func bind[T any](field string) (binding, error) {
	s, err := orm.SchemaOf[T]()
	if err != nil {
		return binding{}, err
	}
	var lf orm.LOBField
	found := false
	for _, x := range s.LOBFields {
		if x.GoName == field {
			lf, found = x, true
			break
		}
	}
	if !found {
		return binding{}, fmt.Errorf("lob: %s has no orm.LOB field %q", s.Table, field)
	}
	if s.PK == nil {
		return binding{}, fmt.Errorf("lob: %s needs a single primary key to address large objects", s.Table)
	}
	return binding{table: s.Table, store: orm.LOBStoreName(s.Table, lf.Column), lf: lf, pkCol: s.PK.Column, pkIndex: s.PK.GoIndex}, nil
}

// creator is the minimal allocation surface ensure needs, satisfied by a pooled
// *blobstore.Store, a transaction-joining *blobstore.ConnStore and a remote
// store.
type creator interface {
	Create(ctx context.Context, opts ...blobstore.CreateOption) (int64, error)
	Delete(ctx context.Context, id int64) error
}

// ensure returns the object id for the field, allocating (and persisting back to
// the row) one on first access. The id-writeback runs through sess, so when sess
// is a transaction-bound session the writeback joins that transaction.
func ensure[T any](ctx context.Context, sess liteorm.Session, c creator, rv reflect.Value, b binding, createOpts ...blobstore.CreateOption) (int64, error) {
	fv := rv.FieldByIndex(b.lf.GoIndex)
	if id := fv.Int(); id != 0 {
		return id, nil
	}
	id, err := c.Create(ctx, createOpts...)
	if err != nil {
		return 0, err
	}
	if err := persistID[T](ctx, sess, rv, b, id); err != nil {
		err = fmt.Errorf("lob: persist object id: %w", err)
		// Don't leak the object just created: no row names it.
		if derr := detached(ctx, func(ctx context.Context) error { return c.Delete(ctx, id) }); derr != nil {
			err = errors.Join(err, fmt.Errorf("lob: free object: %w", derr))
		}
		return 0, err
	}
	fv.SetInt(id)
	return id, nil
}

// persistID writes id (0 to clear) into the row's LOB id column through sess.
// Callers mirror the value into the in-memory field on success.
func persistID[T any](ctx context.Context, sess liteorm.Session, rv reflect.Value, b binding, id int64) error {
	pkv := rv.FieldByIndex(b.pkIndex).Interface()
	pkRef := string(sess.Dialect().QuoteIdent(nil, b.pkCol))
	_, err := query.Update[T](sess).Set(query.Col[int64](b.lf.Column).To(id)).Where(pkRef+" = ?", pkv).Exec(ctx)
	return err
}

// storedID reads back the object id the row holds, 0 when it is NULL or there
// is no such row.
func storedID(ctx context.Context, sess liteorm.Session, rv reflect.Value, b binding) (int64, error) {
	d := sess.Dialect()
	q := string(d.QuoteIdent(nil, b.lf.Column))
	q = "SELECT " + q + " FROM " + string(d.QuoteIdent(nil, b.table)) + " WHERE " + string(d.QuoteIdent(nil, b.pkCol)) + " = ?"
	rows, err := sess.Query(ctx, q, rv.FieldByIndex(b.pkIndex).Interface())
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	var id sql.NullInt64
	if rows.Next() {
		if err := rows.Scan(&id); err != nil {
			return 0, err
		}
	}
	return id.Int64, rows.Err()
}

// wholeObjectStore is one LOB column's object store for the operations that
// move whole objects (WriteFrom, ReadAll, Size, Drop): the in-process blobstore
// of a local database, or the server's over a remote session. resolveStore
// picks it once per call.
type wholeObjectStore interface {
	creator
	// createOptions converts per-call options to the options the store's Create
	// takes, or reports the options it cannot honor.
	createOptions(o objOptions) ([]blobstore.CreateOption, error)
	writeFrom(ctx context.Context, id int64, r io.Reader) (int64, error)
	readAll(ctx context.Context, id int64) ([]byte, error)
	size(ctx context.Context, id int64) (int64, error)
}

// resolveStore returns the whole-object store backing b on sess: remote for a
// remote SQLite session, local for a database opened in-process, and
// sqlite.ErrUnsupportedSession for anything else (another dialect, or a
// transaction handle). The local store is opened on first use.
func resolveStore(sess liteorm.Session, b binding) (wholeObjectStore, error) {
	if db, ok := remote.DB(sess); ok {
		return remoteStore{db: db, name: b.store}, nil
	}
	l, ok := localOf(sess)
	if !ok {
		return nil, sqlite.ErrUnsupportedSession
	}
	return &localStore{l: l, b: b}, nil
}

// localStore is a column's in-process blobstore, opened (from the cache) on
// first use.
type localStore struct {
	l  local
	b  binding
	st *blobstore.Store
}

func (s *localStore) open() (*blobstore.Store, error) {
	if s.st == nil {
		st, err := s.l.storeForField(s.b)
		if err != nil {
			return nil, err
		}
		s.st = st
	}
	return s.st, nil
}

func (s *localStore) Create(ctx context.Context, opts ...blobstore.CreateOption) (int64, error) {
	st, err := s.open()
	if err != nil {
		return 0, err
	}
	return st.Create(ctx, opts...)
}

// Delete frees the object; one already gone is not an error.
func (s *localStore) Delete(ctx context.Context, id int64) error {
	st, err := s.open()
	if err != nil {
		return err
	}
	if err := st.Delete(ctx, id); err != nil && !errors.Is(err, blobstore.ErrNotFound) {
		return err
	}
	return nil
}

func (s *localStore) createOptions(o objOptions) ([]blobstore.CreateOption, error) {
	return o.createOpts(), nil
}

// writeFrom streams r into the object from offset 0 in one engine transaction.
func (s *localStore) writeFrom(ctx context.Context, id int64, r io.Reader) (int64, error) {
	st, err := s.open()
	if err != nil {
		return 0, err
	}
	return st.WriteAtFrom(ctx, id, 0, r)
}

func (s *localStore) readAll(ctx context.Context, id int64) ([]byte, error) {
	st, err := s.open()
	if err != nil {
		return nil, err
	}
	size, err := st.Size(ctx, id)
	if err != nil {
		return nil, err
	}
	rd, err := st.Reader(ctx, id)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, size)
	n, err := rd.ReadAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:n], nil
}

func (s *localStore) size(ctx context.Context, id int64) (int64, error) {
	st, err := s.open()
	if err != nil {
		return 0, err
	}
	return st.Size(ctx, id)
}

// OpenWriter returns an io.WriterAt+io.Closer over the row's large-object content,
// allocating the backing object (and writing its id back into row) on first use.
// Offsets may be written in any order; gaps are sparse. A WithCompression option
// sets the at-rest compression of the object allocated on first use, overriding
// the field's tag default for that object only.
func OpenWriter[T any](ctx context.Context, sess liteorm.Session, row *T, field string, opts ...ObjectOption) (*blobstore.Writer, error) {
	l, ok := localOf(sess)
	if !ok {
		return nil, sqlite.ErrUnsupportedSession
	}
	b, err := bind[T](field)
	if err != nil {
		return nil, err
	}
	st, err := l.storeForField(b)
	if err != nil {
		return nil, err
	}
	id, err := ensure[T](ctx, sess, st, reflect.ValueOf(row).Elem(), b, collect(opts).createOpts()...)
	if err != nil {
		return nil, err
	}
	return st.Writer(ctx, id)
}

// OpenReader returns an io.ReaderAt+io.Closer over the row's large-object content.
// A field that has never been written returns ErrNotAllocated (treat as empty).
func OpenReader[T any](ctx context.Context, sess liteorm.Session, row *T, field string) (*blobstore.Reader, error) {
	l, ok := localOf(sess)
	if !ok {
		return nil, sqlite.ErrUnsupportedSession
	}
	b, err := bind[T](field)
	if err != nil {
		return nil, err
	}
	id := reflect.ValueOf(row).Elem().FieldByIndex(b.lf.GoIndex).Int()
	if id == 0 {
		return nil, ErrNotAllocated
	}
	st, err := l.storeForField(b)
	if err != nil {
		return nil, err
	}
	return st.Reader(ctx, id)
}

// Size reports the logical byte length of the row's content (0 if never written).
func Size[T any](ctx context.Context, sess liteorm.Session, row *T, field string) (int64, error) {
	b, err := bind[T](field)
	if err != nil {
		return 0, err
	}
	id := reflect.ValueOf(row).Elem().FieldByIndex(b.lf.GoIndex).Int()
	if id == 0 {
		return 0, nil
	}
	st, err := resolveStore(sess, b)
	if err != nil {
		return 0, err
	}
	return st.size(ctx, id)
}

// Truncate sets the row's content to exactly size bytes (growing sparsely or
// shrinking), allocating the object first if needed. A WithCompression option
// sets the at-rest compression of the object if this call is what allocates it.
func Truncate[T any](ctx context.Context, sess liteorm.Session, row *T, field string, size int64, opts ...ObjectOption) error {
	l, ok := localOf(sess)
	if !ok {
		return sqlite.ErrUnsupportedSession
	}
	b, err := bind[T](field)
	if err != nil {
		return err
	}
	rv := reflect.ValueOf(row).Elem()
	if size == 0 && rv.FieldByIndex(b.lf.GoIndex).Int() == 0 {
		return nil // already empty + unallocated
	}
	st, err := l.storeForField(b)
	if err != nil {
		return err
	}
	id, err := ensure[T](ctx, sess, st, rv, b, collect(opts).createOpts()...)
	if err != nil {
		return err
	}
	return st.Truncate(ctx, id, size)
}

// Drop frees the row's content object and resets the field to unallocated. It is
// a no-op for a field that was never written. Call it when hard-deleting a row
// (e.g. from a BeforeDelete hook) so the content does not outlive its owner.
//
// When Drop fails, the row, the struct and the content are as they were. It does nothing
// when ctx has ended, and goes on to the end when ctx ends later.
func Drop[T any](ctx context.Context, sess liteorm.Session, row *T, field string) error {
	b, err := bind[T](field)
	if err != nil {
		return err
	}
	st, err := resolveStore(sess, b)
	if err != nil {
		return err
	}
	rv := reflect.ValueOf(row).Elem()
	id := rv.FieldByIndex(b.lf.GoIndex).Int()
	if id == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return deallocate[T](ctx, sess, st, rv, b, id)
}
