package random_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
)

// strangers adds to each table of c what no model knows: columns, an index, a trigger and a
// view.
func (r *worldRun) strangers(ctx context.Context, c catalog) error {
	quote := func(s string) string { return string(r.db.Dialect().QuoteIdent(nil, s)) }
	stmts := []string{"CREATE TABLE zz_log (what VARCHAR(20))"}
	for i, t := range slices.Sorted(maps.Keys(c)) {
		name := quote(t)
		stmts = append(stmts,
			fmt.Sprintf("ALTER TABLE %s ADD zz_note VARCHAR(20)", name),
			fmt.Sprintf("ALTER TABLE %s ADD zz_state INTEGER DEFAULT 3 NOT NULL", name),
			fmt.Sprintf("CREATE INDEX zz_ix_%d ON %s (zz_state, zz_note)", i, name),
			fmt.Sprintf("CREATE VIEW zz_view_%d AS SELECT zz_note, zz_state FROM %s", i, name),
		)
		log := "INSERT INTO zz_log (what) VALUES ('seen')"
		switch r.tr.name {
		case "sqlite":
			stmts = append(stmts, fmt.Sprintf("CREATE TRIGGER zz_trigger_%d AFTER UPDATE ON %s BEGIN %s; END", i, name, log))
		case "postgres":
			stmts = append(stmts, "CREATE OR REPLACE FUNCTION zz_seen() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN "+log+"; RETURN NEW; END $$",
				fmt.Sprintf("CREATE TRIGGER zz_trigger_%d AFTER UPDATE ON %s FOR EACH ROW EXECUTE FUNCTION zz_seen()", i, name))
		case "mssql":
			stmts = append(stmts, fmt.Sprintf("CREATE TRIGGER zz_trigger_%d ON %s AFTER UPDATE AS BEGIN SET NOCOUNT ON; %s; END", i, name, log))
		default:
			stmts = append(stmts, fmt.Sprintf("CREATE TRIGGER zz_trigger_%d AFTER UPDATE ON %s FOR EACH ROW %s", i, name, log))
		}
	}
	for _, s := range stmts {
		if _, err := r.db.Exec(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}

// TestRandomStrangers migrates the tables of a world to another version after somebody has
// added columns, indexes, triggers and views that no model has: all of it stays, with the
// rows, and so does whatever else the tables had. A migration that is refused is counted. The variables are those of TestRandom.
func TestRandomStrangers(t *testing.T) {
	first, count := envInt("LITEORM_RANDOM_SEED", 1), envInt("LITEORM_RANDOM_SEEDS", 3)
	second := targets(t)
	for i, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			ctx := context.Background()
			r := &worldRun{tr: &tg.traits, ddl: &ddlObserver{}, stats: map[string]int{}}
			var err error
			if r.db, err = tg.open(ctx, time.Now, liteorm.WithObserver(r.ddl)); err != nil {
				t.Fatal(err)
			}
			defer r.db.Close()
			if r.fresh, err = second[i].open(ctx, time.Now); err != nil {
				t.Fatal(err)
			}
			defer r.fresh.Close()
			for seed := uint64(first); seed < uint64(first+count); seed++ {
				r.world = int(seed) % len(worlds)
				steps := newGenerator(seed).worldSteps(r.world, 2)
				if err := r.besideStrangers(ctx, steps[0], steps[1]); err != nil {
					t.Errorf("%s: seed %d, world %d: %v\nthen %v: %v", tg.traits.name, seed, r.world, steps[0], steps[1], err)
				}
			}
			for _, k := range slices.Sorted(maps.Keys(r.stats)) {
				t.Logf("%6d %s", r.stats[k], k)
			}
		})
	}
}

func (r *worldRun) besideStrangers(ctx context.Context, from, to worldStep) error {
	if err := wipe(ctx, r.db, r.tr); err != nil {
		return err
	}
	r.serial, r.keys = map[string]int{}, map[string][]string{}
	from.mode = worldAll
	if err := r.step(ctx, from); err != nil {
		return err
	}
	c, _, err := r.state(ctx)
	if err != nil || len(c) == 0 {
		return err // the server refuses the models
	}
	if err := r.strangers(ctx, c); err != nil {
		return err
	}
	before, rows, err := r.state(ctx)
	if err != nil {
		return err
	}
	models := r.models(to)
	renamed := map[string]string{}
	for _, m := range models {
		prev := previousTable(m)
		if before[m.table()] == nil && before[prev] != nil {
			renamed[prev] = m.table()
		}
		r.keys[m.table()] = keyColumns(m.typ())
	}
	what := "migrated"
	if to.mode >= worldScript && len(renamed) == 0 {
		what, to.mode = "by scripts", worldScript
		err = r.scripts(ctx, to, models, before)
	} else {
		to.mode = min(to.mode, worldEach)
		err = to.migrate(ctx, r.db, models)
	}
	if err != nil {
		what = "refused: " + withoutNames(err)
	}
	r.stats[what]++
	after, now, err := r.state(ctx)
	if err != nil {
		return err
	}
	if what == "migrated" {
		r.ddl.stmts = nil
		if err := to.migrate(ctx, r.db, models); err != nil {
			return fmt.Errorf("a second time: %w", err)
		}
		if len(r.ddl.stmts) > 0 {
			return fmt.Errorf("a second migration ran %q", r.ddl.stmts)
		}
	}
	for from, to := range renamed {
		if after[from] != nil {
			delete(renamed, from) // it was refused
			continue
		}
		before.rename(from, to)
	}
	if err := rows.lost(now, renamed, func(string, string) bool { return false }); err != nil {
		return err
	}
	for t, parts := range before {
		for p, def := range parts {
			got, ok := after[t][p]
			own := strings.HasPrefix(p, "index") && !strings.Contains(p, "zz_") // an index of a model may be replaced
			named := p == "view" || strings.HasPrefix(p, "trigger")             // it says the table's name
			if same := got == def || named && len(renamed) > 0; !own && (!ok || !same) {
				return fmt.Errorf("%s (%v): table %s had %s %s, now %q", what, to, t, p, def, got)
			}
			if strings.Contains(t+p, "zz_") {
				r.stats["parts of strangers kept"]++
			}
		}
	}
	return nil
}
