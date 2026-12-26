package store

import (
	"context"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Row-level security shows a transaction only the rows of the household it names
// (SPEC §17). The setting goes in the BEGIN, so it costs no round trip, and is
// LOCAL, so a pooled connection never carries it to the next caller.

func householdTx(hh domain.HouseholdID) pgx.TxOptions {
	return pgx.TxOptions{BeginQuery: `BEGIN; SET LOCAL plantation.household_id = '` + hh.String() + `'`}
}

var everyoneTx = pgx.TxOptions{BeginQuery: `BEGIN; SET LOCAL plantation.all_households = 'on'`}

// asHousehold retries fn in a transaction that sees only hh's rows.
func asHousehold(ctx context.Context, pool *pgxpool.Pool, hh domain.HouseholdID, fn func(pgx.Tx) error) error {
	return Retry(ctx, func(ctx context.Context) error {
		return pgx.BeginTxFunc(ctx, pool, householdTx(hh), fn)
	})
}

// asEveryone is asHousehold for SPEC §17's shared methods: fn sees every
// household's rows.
func asEveryone(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return Retry(ctx, func(ctx context.Context) error {
		return pgx.BeginTxFunc(ctx, pool, everyoneTx, fn)
	})
}

// RowSecurityInForce reports whether the policies bind the role the pool
// connects as. A superuser, or a role with BYPASSRLS, sees every row whatever
// they say.
func RowSecurityInForce(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var bound bool
	err := Retry(ctx, func(ctx context.Context) error {
		return pool.QueryRow(ctx,
			`SELECT NOT (rolsuper OR rolbypassrls) FROM pg_roles WHERE rolname = current_user`).Scan(&bound)
	})
	return bound, err
}
