package orm

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// permutations returns every ordering of 0..n-1.
func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for i := 0; i <= len(p); i++ {
			out = append(out, slices.Concat(p[:i], []int{n - 1}, p[i:]))
		}
	}
	return out
}

// planSummary renders a plan order-independently: created model indexes,
// changed pairs as model<-live, and unclaimed live indexes, each sorted.
func planSummary(p indexPlan) string {
	var created, changed, unclaimed []string
	for _, c := range p.create {
		created = append(created, c.model.Name)
	}
	for _, c := range p.changed {
		changed = append(changed, c.model.Name+"<-"+c.info.Name)
	}
	for _, l := range p.unclaimed {
		unclaimed = append(unclaimed, l.Name)
	}
	slices.Sort(created)
	slices.Sort(changed)
	slices.Sort(unclaimed)
	return fmt.Sprintf("create=%v changed=%v unclaimed=%v", created, changed, unclaimed)
}

// The claiming result is the same for every order of the model's and the live
// table's indexes, and never creates an index under a name a live index holds.
func TestClaimIndexesOrderIndependent(t *testing.T) {
	cases := []struct {
		name   string
		table  string
		models []Index
		live   []IndexInfo
		want   string
	}{
		{
			// A single-column leftover under the name the model now gives a
			// composite index, next to a plain index on its first column.
			name:  "leftover named after a composite index",
			table: "config_versions",
			models: []Index{
				{Name: "ix_config_versions_file_type", Columns: []string{"file_type"}},
				{Name: "idx_cv_file", Columns: []string{"file_type", "file_name"}},
			},
			live: []IndexInfo{{Name: "idx_cv_file", Columns: []string{"file_type"}}},
			want: "create=[ix_config_versions_file_type] changed=[idx_cv_file<-idx_cv_file] unclaimed=[]",
		},
		{
			// gorm `unique;uniqueIndex:idx_email2` with only idx_email2 live.
			name:  "two unique indexes, one live",
			table: "accounts",
			models: []Index{
				{Name: "ux_accounts_email", Columns: []string{"email"}, Unique: true},
				{Name: "idx_email2", Columns: []string{"email"}, Unique: true},
			},
			live: []IndexInfo{{Name: "idx_email2", Columns: []string{"email"}, Unique: true}},
			want: "create=[ux_accounts_email] changed=[] unclaimed=[]",
		},
		{
			name:  "live index named after another model index",
			table: "t",
			models: []Index{
				{Name: "idx_a", Columns: []string{"x"}},
				{Name: "idx_b", Columns: []string{"y"}},
			},
			live: []IndexInfo{{Name: "idx_b", Columns: []string{"x"}}},
			want: "create=[idx_a] changed=[idx_b<-idx_b] unclaimed=[]",
		},
		{
			// idx_a finds its exact match under another name, so the live
			// idx_a — holding idx_b's definition — is no longer reserved for
			// it and satisfies idx_b: nothing is built.
			name:  "live index named after a model index that matched elsewhere",
			table: "t",
			models: []Index{
				{Name: "idx_a", Columns: []string{"x"}},
				{Name: "idx_b", Columns: []string{"y"}},
			},
			live: []IndexInfo{
				{Name: "idx_a", Columns: []string{"y"}},
				{Name: "idx_other", Columns: []string{"x"}},
			},
			want: "create=[] changed=[] unclaimed=[]",
		},
		{
			// A chain of hand-offs: idx_a matches idx_other, which frees the
			// live idx_a for idx_b, which frees the live idx_b for idx_c.
			name:  "chain of live indexes named after model indexes",
			table: "t",
			models: []Index{
				{Name: "idx_a", Columns: []string{"x"}},
				{Name: "idx_b", Columns: []string{"y"}},
				{Name: "idx_c", Columns: []string{"z"}},
			},
			live: []IndexInfo{
				{Name: "idx_a", Columns: []string{"y"}},
				{Name: "idx_b", Columns: []string{"z"}},
				{Name: "idx_other", Columns: []string{"x"}},
			},
			want: "create=[] changed=[] unclaimed=[]",
		},
		{
			// The same with a different predicate: idx_b supersedes the live
			// idx_a instead of being built next to it.
			name:  "supersede of a live index whose namesake matched elsewhere",
			table: "t",
			models: []Index{
				{Name: "idx_a", Columns: []string{"x"}},
				{Name: "idx_b", Columns: []string{"y"}, Where: "y > 0"},
			},
			live: []IndexInfo{
				{Name: "idx_a", Columns: []string{"y"}},
				{Name: "idx_other", Columns: []string{"x"}},
			},
			want: "create=[] changed=[idx_b<-idx_a] unclaimed=[]",
		},
		{
			// Two partial unique indexes could supersede one full unique
			// constraint: the generated-name one does, the named one is created.
			name:  "one live index, two supersede candidates",
			table: "email_items",
			models: []Index{
				{Name: "ux_email_items_email", Columns: []string{"email"}, Unique: true, Where: `"deleted_at" IS NULL`},
				{Name: "idx_email2", Columns: []string{"email"}, Unique: true, Where: `"deleted_at" IS NULL`},
			},
			live: []IndexInfo{{Name: "sqlite_autoindex_email_items_1", Columns: []string{"email"}, Unique: true, Constraint: true}},
			want: "create=[idx_email2] changed=[ux_email_items_email<-sqlite_autoindex_email_items_1] unclaimed=[]",
		},
		{
			// An exact match under another name wins over a same-named
			// expression index, which is left unclaimed.
			name:  "exact matches under other names, plus an unmatched one",
			table: "t",
			models: []Index{
				{Name: "ix_t_a", Columns: []string{"a"}},
				{Name: "ix_t_b", Columns: []string{"b"}},
				{Name: "idx_ab", Columns: []string{"a", "b"}, Unique: true},
			},
			live: []IndexInfo{
				{Name: "idx_t_b", Columns: []string{"b"}},
				{Name: "idx_t_a", Columns: []string{"a"}},
				{Name: "ux_a", Columns: []string{"a"}, Unique: true},
				{Name: "ix_t_b", Columns: []string{"lower(b)"}, Expression: true},
			},
			want: "create=[idx_ab] changed=[] unclaimed=[ix_t_b ux_a]",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, mp := range permutations(len(c.models)) {
				for _, lp := range permutations(len(c.live)) {
					models := make([]Index, len(mp))
					specs := make([]indexSpec, len(mp))
					for k, i := range mp {
						models[k] = c.models[i]
						ix := c.models[i]
						specs[k] = indexSpec{Name: ix.Name, Table: c.table, Columns: ix.Columns, Unique: ix.Unique, Where: ix.Where}
					}
					live := make([]IndexInfo, len(lp))
					for k, j := range lp {
						live[k] = c.live[j]
					}
					plan := claimIndexes(c.table, models, specs, live, foldAll)
					if got := planSummary(plan); got != c.want {
						t.Fatalf("models %v, live %v:\n got %s\nwant %s", mp, lp, got, c.want)
					}
					for _, p := range plan.create {
						if slices.ContainsFunc(live, func(l IndexInfo) bool { return strings.EqualFold(l.Name, p.spec.Name) }) {
							t.Fatalf("models %v, live %v: creates %s, which a live index holds", mp, lp, p.spec.Name)
						}
					}
				}
			}
		})
	}
}

// The plan lists model indexes in the models' order and unclaimed live indexes
// in the live order. A same-named expression index counts as the model index's
// match: nothing is created or reported for it.
func TestClaimIndexesPlanOrder(t *testing.T) {
	models := []Index{
		{Name: "idx_z", Columns: []string{"z"}},
		{Name: "idx_expr", Columns: []string{"e"}},
		{Name: "idx_c", Columns: []string{"c"}, Where: "c > 0"},
		{Name: "idx_a", Columns: []string{"a"}},
		{Name: "idx_b", Columns: []string{"b"}, Unique: true, Where: "b > 0"},
	}
	specs := make([]indexSpec, len(models))
	for i, ix := range models {
		specs[i] = indexSpec{Name: ix.Name, Table: "t", Columns: ix.Columns, Unique: ix.Unique, Where: ix.Where}
	}
	live := []IndexInfo{
		{Name: "old_y", Columns: []string{"y"}},
		{Name: "idx_c", Columns: []string{"c"}},
		{Name: "idx_expr", Columns: []string{"lower(e)"}, Expression: true},
		{Name: "full_b", Columns: []string{"b"}, Unique: true},
		{Name: "old_x", Columns: []string{"x"}},
	}
	plan := claimIndexes("t", models, specs, live, foldAll)
	var created, changed, unclaimed []string
	for _, c := range plan.create {
		created = append(created, c.model.Name)
	}
	for _, c := range plan.changed {
		changed = append(changed, c.model.Name+"<-"+c.info.Name+":"+c.live.Name)
	}
	for _, l := range plan.unclaimed {
		unclaimed = append(unclaimed, l.Name)
	}
	got := fmt.Sprintf("create=%v changed=%v unclaimed=%v", created, changed, unclaimed)
	want := "create=[idx_z idx_a] changed=[idx_c<-idx_c:idx_c idx_b<-full_b:full_b] unclaimed=[old_y old_x]"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// A live index of another kind than CREATE INDEX builds, such as a hash or
// columnstore index, never equals a model index, nor has its shape: a model index
// over its columns is created and the live one is left unclaimed; one with its
// name supersedes it.
func TestClaimIndexesOfAnotherKind(t *testing.T) {
	models := []Index{
		{Name: "ix_ab", Columns: []string{"a", "b"}},
		{Name: "store", Columns: []string{"a"}},
	}
	specs := make([]indexSpec, len(models))
	for i, ix := range models {
		specs[i] = indexSpec{Name: ix.Name, Table: "t", Columns: ix.Columns}
	}
	for _, c := range []struct {
		live []IndexInfo
		want string
	}{
		{[]IndexInfo{{Name: "cs", Columns: []string{"a", "b"}, otherKind: true}}, "create=[ix_ab store] changed=[] unclaimed=[cs]"},
		{[]IndexInfo{{Name: "store", Columns: []string{"a"}, otherKind: true}}, "create=[ix_ab] changed=[store<-store] unclaimed=[]"},
		{[]IndexInfo{{Name: "cs", Columns: []string{"a", "b"}}}, "create=[store] changed=[] unclaimed=[]"},
	} {
		plan := claimIndexes("t", models, specs, c.live, foldAll)
		var created, changed, unclaimed []string
		for _, p := range plan.create {
			created = append(created, p.model.Name)
		}
		for _, p := range plan.changed {
			changed = append(changed, p.model.Name+"<-"+p.info.Name)
		}
		for _, l := range plan.unclaimed {
			unclaimed = append(unclaimed, l.Name)
		}
		if got := fmt.Sprintf("create=%v changed=%v unclaimed=%v", created, changed, unclaimed); got != c.want {
			t.Errorf("%+v:\ngot  %s\nwant %s", c.live, got, c.want)
		}
	}
}
