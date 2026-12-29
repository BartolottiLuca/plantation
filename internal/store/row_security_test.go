package store

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// unsecured are the tables that name a household or a plant and still have no
// policy, each with why.
var unsecured = map[string]string{
	"users": "read before a household is known; household_id is only which one is in use",
}

func scopedTables(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT DISTINCT c.relname::text
		FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind = 'r'
			AND a.attname IN ('household_id', 'plant_id', 'species_id') AND NOT a.attisdropped
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(tables, func(name string) bool { return unsecured[name] != "" })
}

func TestEveryScopedTableHasAForcedPolicy(t *testing.T) {
	pool := migratedPool(t)
	tables := scopedTables(t, pool)
	if len(tables) < 12 || !slices.Contains(tables, "plants") {
		t.Fatalf("found only %v: the query is not reading the schema", tables)
	}
	for _, table := range tables {
		var forced bool
		var policies int
		if err := pool.QueryRow(context.Background(), `
			SELECT relrowsecurity AND relforcerowsecurity, (SELECT count(*) FROM pg_policy WHERE polrelid = c.oid)
			FROM pg_class c WHERE c.oid = $1::regclass`, table).Scan(&forced, &policies); err != nil {
			t.Fatal(err)
		}
		if !forced || policies == 0 {
			t.Errorf("%s: forced = %v, %d policies; it holds a household's rows, so it needs a policy or a reason in unsecured",
				table, forced, policies)
		}
	}
}

func TestRowSecurityInForce(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	if ok, err := RowSecurityInForce(ctx, pool); err != nil || !ok {
		t.Errorf("as an ordinary role = %v, %v; want true", ok, err)
	}
	all := raw(t, pool)
	var super bool
	if err := all.QueryRow(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname = current_user`).Scan(&super); err != nil {
		t.Fatal(err)
	}
	if ok, err := RowSecurityInForce(ctx, all); err != nil || ok == super {
		t.Errorf("as the DSN's role, superuser %v = %v, %v", super, ok, err)
	}
}

// Every statement here is one that forgot its household condition.
func TestRowSecurityHoldsAStatementToItsHousehold(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	all := raw(t, pool)
	catalog := mustSpecies(t, NewSpeciesRepo(pool), "monstera-deliciosa")
	a := mustHousehold(t, NewHouseholdRepo(pool), "A")
	b := mustHousehold(t, NewHouseholdRepo(pool), "B")
	plantOf := map[domain.HouseholdID]uuid.UUID{}
	speciesOf := map[domain.HouseholdID]uuid.UUID{}
	for hh, name := range map[domain.HouseholdID]string{a: "a", b: "b"} {
		member := mustMember(t, pool, name+"@example.com", hh)
		mustInvite(t, pool, hh, member, "guest@example.com")
		s := testSpecies("ficus-lyrata")
		s.Tasks = []domain.SpeciesTask{{Slug: "feed", Kind: domain.Fertilize, Label: "Feed", IntervalDays: 30}}
		own, err := NewSpeciesRepo(pool).Create(ctx, hh, s)
		if err != nil {
			t.Fatal(err)
		}
		p, err := NewPlantRepo(pool).Create(ctx, hh, domain.Plant{
			Name: name, SpeciesID: own.ID, Location: domain.Indoor, PotDiameterCM: 12, FExposure: 1, Active: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		plantOf[hh], speciesOf[hh] = p.ID, own.ID
		if _, err := NewCareEventRepo(pool).Add(ctx, hh, domain.CareEvent{PlantID: p.ID, Kind: domain.Water, DoneAt: invitedAt, Source: "web"}); err != nil {
			t.Fatal(err)
		}
		if err := NewCareTaskRepo(pool).Enable(ctx, hh, p.ID, "feed"); err != nil {
			t.Fatal(err)
		}
		if _, err := NewClimateRepo(pool).AddSamples(ctx, hh, []ClimateSample{{RoomID: mustRoom(t, pool, hh, "Hall"), ObservedAt: invitedAt}}); err != nil {
			t.Fatal(err)
		}
		if _, err := NewHouseholdTokenRepo(pool).Create(ctx, hh, "pi", []byte(name)); err != nil {
			t.Fatal(err)
		}
		if _, err := NewDraftRepo(pool).Start(ctx, hh, NewDraft{Now: invitedAt, Model: "m", Most: 1, Budget: 10}); err != nil {
			t.Fatal(err)
		}
		if _, err := NewNotificationRepo(pool).Claim(ctx, hh, "digest:2026-09-01", "digest"); err != nil {
			t.Fatal(err)
		}
		if err := NewNotificationTargetRepo(pool).SetWebhook(ctx, hh, "https://hooks.example/"+name); err != nil {
			t.Fatal(err)
		}
		if err := NewTadoTokenRepo(pool).WithLock(ctx, hh, func(ctx context.Context, tok TadoToken, w TadoTokenWriter) error {
			return w.Write(ctx, tok)
		}); err != nil {
			t.Fatal(err)
		}
	}

	// owned counts the rows of table that are hh's, told by a role the policies
	// do not bind.
	owned := func(t *testing.T, table string, hh domain.HouseholdID) int {
		t.Helper()
		where := `household_id = $1`
		switch table {
		case "care_events", "care_tasks":
			where = `plant_id IN (SELECT id FROM plants WHERE household_id = $1)`
		case "species_tasks":
			where = `species_id IN (SELECT id FROM species WHERE household_id = $1)`
		}
		var n int
		if err := all.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE `+where, uuid.UUID(hh)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	count := func(q interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}, table string) (n int) {
		t.Helper()
		if err := q.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	for _, table := range scopedTables(t, pool) {
		t.Run(table, func(t *testing.T) {
			mine := owned(t, table, a)
			if mine == 0 || owned(t, table, b) == 0 {
				t.Fatalf("%s was not seeded for both households", table)
			}
			want := mine
			if table == "species" {
				want++ // the shared one
			}
			if n := count(pool, table); n != 0 {
				t.Errorf("naming no household: %d rows, want 0", n)
			}
			if err := asHousehold(ctx, pool, a, func(tx pgx.Tx) error {
				if n := count(tx, table); n != want {
					t.Errorf("as A: %d rows, want A's %d", n, want)
				}
				// Locking a row takes the right to change it.
				tag, err := tx.Exec(ctx, `SELECT 1 FROM `+table+` FOR UPDATE`)
				if err == nil && int(tag.RowsAffected()) != mine {
					t.Errorf("as A: may change %d rows, want A's %d", tag.RowsAffected(), mine)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := asEveryone(ctx, pool, func(tx pgx.Tx) error {
				if n, total := count(tx, table), count(all, table); n != total {
					t.Errorf("as everyone: %d rows of %d", n, total)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}

	refused := map[string]struct {
		sql  string
		args []any
	}{
		"insert a row of B's":         {`INSERT INTO invitations (household_id, email, invited_by, expires_at) SELECT $1, 'x@example.com', id, now() FROM users LIMIT 1`, []any{uuid.UUID(b)}},
		"insert care on B's plant":    {`INSERT INTO care_events (plant_id, kind, done_at) VALUES ($1, 'water', now())`, []any{plantOf[b]}},
		"insert a task on B's":        {`INSERT INTO species_tasks (species_id, slug, kind, label, interval_days) VALUES ($1, 'x', 'prune', 'X', 9)`, []any{speciesOf[b]}},
		"insert a shared species":     {`INSERT INTO species (slug, common_name, kc, substrate, mad, base_interval_days, min_interval_days, max_interval_days, min_temp_c) VALUES ('x', 'X', 1, 'peat', 0.5, 7, 3, 21, 5)`, nil},
		"insert a task on a shared":   {`INSERT INTO species_tasks (species_id, slug, kind, label, interval_days) VALUES ($1, 'x', 'prune', 'X', 9)`, []any{catalog.ID}},
		"give a row away":             {`UPDATE household_settings SET household_id = $1`, []any{uuid.UUID(b)}},
		"put a species in the shared": {`UPDATE species SET household_id = NULL`, nil},
	}
	for name, c := range refused {
		t.Run(name, func(t *testing.T) {
			err := asHousehold(ctx, pool, a, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, c.sql, c.args...)
				return err
			})
			if err == nil || !strings.Contains(err.Error(), "row-level security") {
				t.Errorf("as A = %v, want it refused by row-level security", err)
			}
		})
	}
	if err := asHousehold(ctx, pool, a, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE species SET common_name = 'written by A' WHERE household_id IS NULL`)
		if err == nil && tag.RowsAffected() != 0 {
			t.Errorf("A changed %d shared species", tag.RowsAffected())
		}
		return err
	}); err != nil {
		t.Error(err)
	}
}

// The setting lives and dies with its transaction, so a pooled connection never
// hands one household's scope to the next caller.
func TestAHouseholdsScopeEndsWithItsTransaction(t *testing.T) {
	pool := migratedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, opts := range []pgx.TxOptions{householdTx(home), everyoneTx} {
		for _, end := range []func(pgx.Tx) error{
			func(tx pgx.Tx) error { return tx.Commit(ctx) },
			func(tx pgx.Tx) error { return tx.Rollback(ctx) },
		} {
			tx, err := conn.BeginTx(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			var during, after int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM household_settings`).Scan(&during); err != nil {
				t.Fatal(err)
			}
			if err := end(tx); err != nil {
				t.Fatal(err)
			}
			if err := conn.QueryRow(ctx, `SELECT count(*) FROM household_settings`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if during != 1 || after != 0 {
				t.Errorf("%s: %d rows during and %d after, want 1 and 0", opts.BeginQuery, during, after)
			}
		}
	}
}

// A method that reached for the pool would run with no household named, and one
// that asked for everyone would have no second line behind it.
func TestScopedMethodsNameTheirHouseholdToPostgres(t *testing.T) {
	shared := map[string]bool{}
	for _, m := range repoMethods(t) {
		if m.shared() {
			shared[m.name()] = true
		}
	}
	fset := token.NewFileSet()
	var seen int
	for _, name := range sourceFiles(t) {
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !strings.HasSuffix(receiverName(fn.Recv.List[0].Type), "Repo") {
				continue
			}
			repo := receiverName(fn.Recv.List[0].Type)
			method := repo + "." + fn.Name.Name
			seen++
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "asEveryone" && fn.Name.IsExported() && !shared[method] {
					t.Errorf("%s: %s is scoped and asks for every household", fset.Position(call.Pos()), method)
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				inner, ok := sel.X.(*ast.SelectorExpr)
				if !ok || inner.Sel.Name != "pool" || repo == "WeatherRepo" {
					return true
				}
				if named, ok := call.Args[len(call.Args)-1].(*ast.CallExpr); ok && sel.Sel.Name == "BeginTx" {
					if id, ok := named.Fun.(*ast.Ident); ok && id.Name == "householdTx" {
						return true
					}
				}
				t.Errorf("%s: %s uses the pool with no household named: use asHousehold or asEveryone", fset.Position(call.Pos()), method)
				return true
			})
		}
	}
	if seen < 40 {
		t.Fatalf("read only %d methods: the guard is not reading this package", seen)
	}
}
