package random_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The models of the programs in which something fails. Every row has a name, by which it is
// known whatever key the database gave it.

// Crew has relations of each kind, and hooks that write.
type Crew struct {
	ID        int64     `orm:"id,pk"`
	Name      string    `orm:"name,notnull,size:40,uniqueindex:ux_ft_crews_name"`
	Hits      int64     `orm:"hits,notnull,check:hits < 1000"`
	UpdatedAt time.Time `orm:"updated_at,autoupdatetime"`

	Tools  []*Tool  `orm:"fk:crew_id"`
	Badge  *Badge   `orm:"fk:crew_id"`
	Depots []*Depot `orm:"m2m:ft_crew_places,joinfk:crew_id,joinref:place_id"`
}

func (Crew) TableName() string { return "ft_crews" }

// Tool belongs to a Crew or to none, and is deleted softly.
type Tool struct {
	ID        int64      `orm:"id,pk"`
	Name      string     `orm:"name,notnull,size:40,uniqueindex:ux_ft_tools_name"`
	Hits      int64      `orm:"hits,notnull,check:hits < 1000"`
	CrewID    *int64     `orm:"crew_id"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (Tool) TableName() string { return "ft_tools" }

type Badge struct {
	ID     int64  `orm:"id,pk"`
	Name   string `orm:"name,notnull,size:40,uniqueindex:ux_ft_badges_name"`
	Hits   int64  `orm:"hits,notnull,check:hits < 1000"`
	CrewID int64  `orm:"crew_id,notnull"`
}

func (Badge) TableName() string { return "ft_badges" }

// Depot has a key that the program assigns.
type Depot struct {
	ID   int64  `orm:"id,pk,noauto"`
	Name string `orm:"name,notnull,size:40,uniqueindex:ux_ft_places_name"`
	Hits int64  `orm:"hits,notnull,check:hits < 1000"`
}

func (Depot) TableName() string { return "ft_places" }

// Trail is what the hooks write.
type Trail struct {
	ID   int64  `orm:"id,pk"`
	What string `orm:"what,notnull,size:80"`
}

func (Trail) TableName() string { return "ft_trails" }

// hookFault makes the n-th hook of a call fail.
type hookFault struct {
	left int
	fail func() error
}

type hookKey struct{}

func (f *hookFault) run() error {
	if f == nil {
		return nil
	}
	if f.left--; f.left == 0 {
		return f.fail()
	}
	return nil
}

// trail is a hook: it fails where a hookFault says so, and else writes a row.
func trail(ctx context.Context, sess liteorm.Session, what string) error {
	f, _ := ctx.Value(hookKey{}).(*hookFault)
	if err := f.run(); err != nil {
		return err
	}
	return query.NewRepo[Trail](sess).Insert(ctx, &Trail{What: what})
}

func (c *Crew) BeforeSave(ctx context.Context, ev *orm.Event[Crew]) error {
	return trail(ctx, ev.Sess, "saving "+c.Name)
}

func (c *Crew) AfterSave(ctx context.Context, ev *orm.Event[Crew]) error {
	return trail(ctx, ev.Sess, "saved "+c.Name)
}

func (t *Tool) AfterCreate(ctx context.Context, ev *orm.Event[Tool]) error {
	return trail(ctx, ev.Sess, "created "+t.Name)
}

func (t *Tool) AfterDelete(ctx context.Context, ev *orm.Event[Tool]) error {
	return trail(ctx, ev.Sess, "deleted "+t.Name)
}

var faultTables = []string{"ft_crew_places", "ft_trails", "ft_badges", "ft_tools", "ft_places", "ft_crews"}

func faultSchema(ctx context.Context, db *liteorm.DB) error {
	return errors.Join(orm.AutoMigrate[Depot](ctx, db), orm.AutoMigrate[Crew](ctx, db), orm.AutoMigrate[Tool](ctx, db), orm.AutoMigrate[Badge](ctx, db), orm.AutoMigrate[Trail](ctx, db))
}

// faultSeed is the rows that are there before an operation.
type faultSeed struct {
	crews  []*Crew
	tools  []*Tool
	places []*Depot
}

func seedFaults(ctx context.Context, db *liteorm.DB) (*faultSeed, error) {
	for _, table := range faultTables {
		if _, err := db.Exec(ctx, "DELETE FROM "+table); err != nil {
			return nil, err
		}
	}
	s := &faultSeed{}
	for i := range 2 {
		s.crews = append(s.crews, &Crew{Name: fmt.Sprint("crew", i), Hits: int64(i)})
	}
	for i := range 4 {
		s.places = append(s.places, &Depot{ID: int64(i + 1), Name: fmt.Sprint("place", i), Hits: int64(i)})
	}
	err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
		if err := orm.NewRepo[Depot](tx).CreateMany(ctx, s.places, 0); err != nil {
			return err
		}
		for _, c := range s.crews {
			if err := orm.NewRepo[Crew](tx).Create(ctx, c); err != nil {
				return err
			}
		}
		for i := range 4 {
			t := &Tool{Name: fmt.Sprint("tool", i), Hits: int64(i)}
			if i < 2 {
				t.CrewID = &s.crews[0].ID
			}
			if err := orm.NewRepo[Tool](tx).Create(ctx, t); err != nil {
				return err
			}
			s.tools = append(s.tools, t)
		}
		if err := orm.Attach(ctx, tx, s.crews[0], "Depots", s.places[0], s.places[1]); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM ft_trails")
		return err
	})
	return s, err
}

// dumpFaults is what the tables hold, without the keys that the database gave.
func dumpFaults(ctx context.Context, db *liteorm.DB) (string, error) {
	var lines []string
	names, places := map[int64]string{}, map[int64]string{}
	crews, err := query.Select[Crew](db).All(ctx)
	if err != nil {
		return "", err
	}
	for _, c := range crews {
		names[c.ID] = c.Name
		lines = append(lines, fmt.Sprintf("crew %s %d", c.Name, c.Hits))
	}
	tools, err := query.Select[Tool](db).All(ctx)
	if err != nil {
		return "", err
	}
	for _, t := range tools {
		of := "-"
		if t.CrewID != nil {
			of = names[*t.CrewID]
		}
		lines = append(lines, fmt.Sprintf("tool %s %d of %s deleted %t", t.Name, t.Hits, of, t.DeletedAt != nil))
	}
	badges, err := query.Select[Badge](db).All(ctx)
	if err != nil {
		return "", err
	}
	for _, b := range badges {
		lines = append(lines, fmt.Sprintf("badge %s %d of %s", b.Name, b.Hits, names[b.CrewID]))
	}
	all, err := query.Select[Depot](db).All(ctx)
	if err != nil {
		return "", err
	}
	for _, p := range all {
		places[p.ID] = p.Name
		lines = append(lines, fmt.Sprintf("place %s %d", p.Name, p.Hits))
	}
	trails, err := query.Select[Trail](db).All(ctx)
	if err != nil {
		return "", err
	}
	for _, t := range trails {
		lines = append(lines, "trail "+t.What)
	}
	rows, err := db.Query(ctx, "SELECT crew_id, place_id FROM ft_crew_places")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var crew, place int64
		if err := rows.Scan(&crew, &place); err != nil {
			return "", err
		}
		lines = append(lines, fmt.Sprintf("link %s %s", names[crew], places[place]))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n"), rows.Err()
}

// faultOp is an operation that has to be done whole or not at all.
type faultOp struct {
	name string
	// make returns the call, and a check of the structs it was given. The check gets the
	// session of the test's own, whether the call was made on a *liteorm.DB, and its error.
	make func(s *faultSeed) (run func(ctx context.Context, db liteorm.Transactor) error, check func(ctx context.Context, db *liteorm.DB, onDB bool, err error) error)
	// hooked says that on a *liteorm.DB its hooks write in statements of their own.
	hooked bool
	// reads says that it writes nothing.
	reads bool
}

func noCheck(context.Context, *liteorm.DB, bool, error) error { return nil }

// keysAgree checks the keys of structs against the rows with their names. After an error on
// a *liteorm.DB the structs have the keys from before the call, which are zero.
func keysAgree[T any](ctx context.Context, db *liteorm.DB, onDB bool, failed error, key func(*T) (int64, string), vs ...*T) error {
	for _, v := range vs {
		id, name := key(v)
		if failed != nil {
			if onDB && id != 0 {
				return fmt.Errorf("%T %s has the key %d after the error", v, name, id)
			}
			continue
		}
		got, err := query.Select[T](db).Filter(query.Col[string]("name").Eq(name)).First(ctx)
		if err != nil {
			return fmt.Errorf("%T %s: %w", v, name, err)
		}
		if stored, _ := key(&got); stored != id {
			return fmt.Errorf("%T %s has the key %d, and its row %d", v, name, id, stored)
		}
	}
	return nil
}

func crewKey(c *Crew) (int64, string)   { return c.ID, c.Name }
func toolKey(t *Tool) (int64, string)   { return t.ID, t.Name }
func badgeKey(b *Badge) (int64, string) { return b.ID, b.Name }

func manyTools(n int) []*Tool {
	out := make([]*Tool, n)
	for i := range out {
		out[i] = &Tool{Name: fmt.Sprint("new", i), Hits: int64(i % 100)}
	}
	return out
}

func manyPlaces(n int) []Depot {
	out := make([]Depot, n)
	for i := range out {
		out[i] = Depot{ID: int64(100 + i), Name: fmt.Sprint("new", i), Hits: int64(i % 100)}
	}
	return out
}

// placesOver has places that are there and some that aren't.
func placesOver(n int) []Depot {
	return append([]Depot{{ID: 1, Name: "place0", Hits: 50}, {ID: 2, Name: "place1", Hits: 51}}, manyPlaces(n)...)
}

// linked checks the foreign key of structs against their rows.
func linked(tools ...*Tool) func(context.Context, *liteorm.DB, bool, error) error {
	was := make([]*int64, len(tools))
	for i, t := range tools {
		was[i] = t.CrewID
	}
	return func(ctx context.Context, db *liteorm.DB, _ bool, failed error) error {
		for i, t := range tools {
			want := was[i]
			if failed == nil {
				row, err := orm.NewRepo[Tool](db).IncludeDeleted().Get(ctx, t.ID)
				if err != nil {
					return err
				}
				want = row.CrewID
			}
			if (want == nil) != (t.CrewID == nil) || want != nil && *want != *t.CrewID {
				return fmt.Errorf("%s: its struct has another owner than it should (error %v)", t.Name, failed)
			}
		}
		return nil
	}
}

type faultRun = func(ctx context.Context, db liteorm.Transactor) error
type faultCheck = func(ctx context.Context, db *liteorm.DB, onDB bool, err error) error

var faultOps = []faultOp{
	{name: "CreateWithRelations", make: func(s *faultSeed) (faultRun, faultCheck) {
		c := &Crew{Name: "new", Tools: manyTools(3), Badge: &Badge{Name: "new"}, Depots: []*Depot{s.places[0], s.places[2]}}
		return func(ctx context.Context, db liteorm.Transactor) error {
				return orm.NewRepo[Crew](db).CreateWithRelations(ctx, c)
			}, func(ctx context.Context, db *liteorm.DB, onDB bool, err error) error {
				if onDB && err != nil && (c.Tools[0].CrewID != nil || c.Badge.CrewID != 0) {
					return errors.New("a child has a foreign key after the error")
				}
				return errors.Join(keysAgree(ctx, db, onDB, err, crewKey, c), keysAgree(ctx, db, onDB, err, toolKey, c.Tools...), keysAgree(ctx, db, onDB, err, badgeKey, c.Badge))
			}
	}},
	{name: "CreateMany in batches", make: func(*faultSeed) (faultRun, faultCheck) {
		vs := manyTools(5)
		return func(ctx context.Context, db liteorm.Transactor) error {
				return orm.NewRepo[Tool](db).CreateMany(ctx, vs, 2)
			}, func(ctx context.Context, db *liteorm.DB, onDB bool, err error) error {
				if db.Dialect().Features()&(dialect.FeatReturning|dialect.FeatOutput) == 0 {
					return nil
				}
				return keysAgree(ctx, db, onDB, err, toolKey, vs...)
			}
	}},
	{name: "CreateMany over the limit", make: func(*faultSeed) (faultRun, faultCheck) {
		ps := manyPlaces(2300)
		vs := make([]*Depot, len(ps))
		for i := range ps {
			vs[i] = &ps[i]
		}
		return func(ctx context.Context, db liteorm.Transactor) error {
			return orm.NewRepo[Depot](db).CreateMany(ctx, vs, 0)
		}, noCheck
	}},
	{name: "InsertMany", make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			return query.NewRepo[Depot](db).InsertMany(ctx, manyPlaces(5))
		}, noCheck
	}},
	{name: "InsertMany over the limit", make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			return query.NewRepo[Depot](db).InsertMany(ctx, manyPlaces(4000))
		}, noCheck
	}},
	{name: "query UpsertMany over the limit", make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			return query.NewRepo[Depot](db).UpsertMany(ctx, placesOver(2300), query.OnConflict("id"))
		}, noCheck
	}},
	{name: "orm UpsertMany in batches", make: func(*faultSeed) (faultRun, faultCheck) {
		ps := placesOver(4)
		vs := make([]*Depot, len(ps))
		for i := range ps {
			vs[i] = &ps[i]
		}
		return func(ctx context.Context, db liteorm.Transactor) error {
			return orm.NewRepo[Depot](db).UpsertMany(ctx, vs, 2, query.OnConflict("id").Set(query.Col[int64]("hits").Inc(1)))
		}, noCheck
	}},
	{name: "InsertManyIfAbsent over the limit", make: func(*faultSeed) (faultRun, faultCheck) {
		var n int64
		return func(ctx context.Context, db liteorm.Transactor) (err error) {
				n, err = query.NewRepo[Depot](db).InsertManyIfAbsent(ctx, placesOver(2300), "id")
				return err
			}, func(_ context.Context, _ *liteorm.DB, _ bool, err error) error {
				if err == nil && n != 2300 || err != nil && n != 0 {
					return fmt.Errorf("InsertManyIfAbsent = %d, %w", n, err)
				}
				return nil
			}
	}},
	{name: "Upsert", make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			return query.NewRepo[Depot](db).Upsert(ctx, &Depot{ID: 1, Name: "place0", Hits: 7}, query.OnConflict("id").Set(query.Col[int64]("hits").Inc(1)))
		}, noCheck
	}},
	{name: "Insert", make: func(*faultSeed) (faultRun, faultCheck) {
		v := &Tool{Name: "new"}
		return func(ctx context.Context, db liteorm.Transactor) error {
				return query.NewRepo[Tool](db).Insert(ctx, v)
			}, func(ctx context.Context, db *liteorm.DB, _ bool, err error) error {
				return keysAgree(ctx, db, false, err, toolKey, v)
			}
	}},
	{name: "Create with hooks", hooked: true, make: func(*faultSeed) (faultRun, faultCheck) {
		v := &Crew{Name: "new"}
		return func(ctx context.Context, db liteorm.Transactor) error {
				return orm.NewRepo[Crew](db).Create(ctx, v)
			}, func(ctx context.Context, db *liteorm.DB, _ bool, err error) error {
				return keysAgree(ctx, db, false, err, crewKey, v)
			}
	}},
	{name: "Save", hooked: true, make: func(s *faultSeed) (faultRun, faultCheck) {
		v := *s.crews[1]
		v.Hits = 9
		return func(ctx context.Context, db liteorm.Transactor) error {
			return orm.NewRepo[Crew](db).Save(ctx, &v)
		}, noCheck
	}},
	{name: "Save of a new key", make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			return orm.NewRepo[Depot](db).Save(ctx, &Depot{ID: 99, Name: "new"})
		}, noCheck
	}},
	{name: "counter", make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			n, err := query.Update[Depot](db).Set(query.Col[int64]("hits").Inc(1)).Where("id = ?", 1).Exec(ctx)
			if err == nil && n != 1 {
				return fmt.Errorf("the update changed %d rows", n)
			}
			return err
		}, noCheck
	}},
	{name: "plain statement", make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			_, err := db.Exec(ctx, "UPDATE ft_places SET hits = hits + 1")
			return err
		}, noCheck
	}},
	{name: "soft Delete", hooked: true, make: func(s *faultSeed) (faultRun, faultCheck) {
		v := *s.tools[0]
		return func(ctx context.Context, db liteorm.Transactor) error {
				return orm.NewRepo[Tool](db).Delete(ctx, &v)
			}, func(ctx context.Context, db *liteorm.DB, _ bool, err error) error {
				if err == nil && v.DeletedAt == nil {
					return errors.New("the struct doesn't say that the row is deleted")
				}
				return nil
			}
	}},
	{name: "ForceDelete", hooked: true, make: func(s *faultSeed) (faultRun, faultCheck) {
		v := *s.tools[0]
		return func(ctx context.Context, db liteorm.Transactor) error {
			return orm.NewRepo[Tool](db).ForceDelete(ctx, &v)
		}, noCheck
	}},
	{name: "DeleteMatching", make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			_, err := orm.NewRepo[Tool](db).Where("hits < ?", 3).DeleteMatching(ctx)
			return err
		}, noCheck
	}},
	{name: "Attach many-to-many", make: func(s *faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			return orm.Attach(ctx, db, s.crews[1], "Depots", s.places...)
		}, noCheck
	}},
	{name: "Detach many-to-many", make: func(s *faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			return orm.Detach(ctx, db, s.crews[0], "Depots", s.places...)
		}, noCheck
	}},
	{name: "Replace many-to-many", make: func(s *faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			a, err := orm.AssociationOf[Crew, Depot](db, s.crews[0], "Depots")
			if err != nil {
				return err
			}
			return a.Replace(ctx, s.places[1:]...)
		}, noCheck
	}},
	{name: "Clear many-to-many", make: func(s *faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			a, err := orm.AssociationOf[Crew, Depot](db, s.crews[0], "Depots")
			if err != nil {
				return err
			}
			return a.Clear(ctx)
		}, noCheck
	}},
	{name: "Attach has-many", make: func(s *faultSeed) (faultRun, faultCheck) {
		tools := s.copies()
		return func(ctx context.Context, db liteorm.Transactor) error {
			a, err := orm.AssociationOf[Crew, Tool](db, s.crews[1], "Tools")
			if err != nil {
				return err
			}
			return a.Attach(ctx, tools...)
		}, linked(tools...)
	}},
	{name: "Detach has-many", make: func(s *faultSeed) (faultRun, faultCheck) {
		tools := s.copies()
		return func(ctx context.Context, db liteorm.Transactor) error {
			a, err := orm.AssociationOf[Crew, Tool](db, s.crews[0], "Tools")
			if err != nil {
				return err
			}
			return a.Detach(ctx, tools...)
		}, linked(tools...)
	}},
	{name: "Replace has-many", make: func(s *faultSeed) (faultRun, faultCheck) {
		tools := s.copies()[1:]
		return func(ctx context.Context, db liteorm.Transactor) error {
			a, err := orm.AssociationOf[Crew, Tool](db, s.crews[0], "Tools")
			if err != nil {
				return err
			}
			return a.Replace(ctx, tools...)
		}, linked(tools...)
	}},
	{name: "transaction", make: func(s *faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			return liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{MaxAttempts: 3}, func(tx *liteorm.Tx) error {
				if _, err := query.Update[Depot](tx).Set(query.Col[int64]("hits").Inc(1)).Where("id = ?", 1).Exec(ctx); err != nil {
					return err
				}
				if err := liteorm.Transaction(ctx, tx, func(sp *liteorm.Tx) error {
					_, err := query.Update[Depot](sp).Set(query.Col[int64]("hits").Inc(1)).Where("id = ?", 2).Exec(ctx)
					return err
				}); err != nil {
					return err
				}
				_, err := query.Update[Depot](tx).Set(query.Col[int64]("hits").Inc(1)).Where("id = ?", 3).Exec(ctx)
				return err
			})
		}, noCheck
	}},
	{name: "All", reads: true, make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			got, err := query.Select[Depot](db).Where("id > ?", 0).All(ctx)
			return complete(len(got), err)
		}, noCheck
	}},
	{name: "Iter", reads: true, make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			n := 0
			var failed error
			for _, err := range query.Select[Depot](db).Iter(ctx) {
				if err != nil {
					failed = err
					break
				}
				n++
			}
			return complete(n, failed)
		}, noCheck
	}},
	{name: "a long result", reads: true, make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			rows, err := db.Query(ctx, "SELECT a.name, b.name, c.name FROM ft_places a CROSS JOIN ft_places b CROSS JOIN ft_places c CROSS JOIN ft_places d CROSS JOIN ft_places e CROSS JOIN ft_places f CROSS JOIN ft_places g")
			if err != nil {
				return err
			}
			n := 0
			for rows.Next() {
				var a, b, c string
				if err := rows.Scan(&a, &b, &c); err != nil {
					_ = rows.Close()
					return err
				}
				n++
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return err
			}
			if n != 1<<14 {
				return fmt.Errorf("%w: %d rows", errShort, n)
			}
			return nil
		}, noCheck
	}},
	{name: "Count", reads: true, make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			n, err := orm.NewRepo[Depot](db).Count(ctx)
			return complete(int(n), err)
		}, noCheck
	}},
	{name: "Exists and Get", reads: true, make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			ok, err := query.Select[Depot](db).Where("id = ?", 1).Exists(ctx)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("Exists says that the row isn't there")
			}
			_, err = orm.NewRepo[Depot](db).Get(ctx, 1)
			return err
		}, noCheck
	}},
	{name: "FindInBatches", reads: true, make: func(*faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			n := 0
			err := orm.NewRepo[Depot](db).FindInBatches(ctx, 2, func(ps []Depot) error { n += len(ps); return nil })
			return complete(n, err)
		}, noCheck
	}},
	{name: "Preload", reads: true, make: func(s *faultSeed) (faultRun, faultCheck) {
		return func(ctx context.Context, db liteorm.Transactor) error {
			c, err := orm.NewRepo[Crew](db).Preload("Tools").Preload("Depots").Get(ctx, s.crews[0].ID)
			if err == nil && (len(c.Tools) != 2 || len(c.Depots) != 2) {
				return fmt.Errorf("the crew has %d tools and %d places without an error", len(c.Tools), len(c.Depots))
			}
			return err
		}, noCheck
	}},
}

// errShort is the error of a read that lost rows and didn't say so.
var errShort = errors.New("the result is short, without an error")

func complete(n int, err error) error {
	if err == nil && n != 4 {
		return fmt.Errorf("%w: %d rows of 4", errShort, n)
	}
	return err
}

// copies returns copies of the tools.
func (s *faultSeed) copies() []*Tool {
	out := make([]*Tool, len(s.tools))
	for i, t := range s.tools {
		c := *t
		out[i] = &c
	}
	return out
}

func sortLines(lines []string) string {
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// diffLines says which lines are in one of two dumps only.
func diffLines(want, got string) string {
	count := map[string]int{}
	for l := range strings.SplitSeq(want, "\n") {
		count[l]--
	}
	for l := range strings.SplitSeq(got, "\n") {
		count[l]++
	}
	var out []string
	for l, n := range count {
		if n != 0 {
			out = append(out, fmt.Sprintf("%+d %s", n, l))
		}
	}
	slices.Sort(out)
	if len(out) > 20 {
		out = append(out[:20], fmt.Sprintf("and %d more", len(out)-20))
	}
	return strings.Join(out, "\n")
}
