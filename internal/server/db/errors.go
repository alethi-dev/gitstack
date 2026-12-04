package db

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// IsUniqueViolation reports whether err is Postgres refusing a row a
// UNIQUE or PRIMARY KEY constraint already holds (SQLSTATE 23505). Stores
// use it to translate driver errors into their domain ErrAlreadyExists
// sentinels.
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// IsUndefinedTable reports whether err is Postgres naming a table that
// does not exist (SQLSTATE 42P01): a database no server has migrated yet.
func IsUndefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

// retryable reports whether err is a serializable transaction losing to a
// concurrent one: a serialization failure (40001) or a deadlock (40P01).
// Running the transaction again is the answer to both.
func retryable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01")
}
