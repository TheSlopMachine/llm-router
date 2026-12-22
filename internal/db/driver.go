package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"strings"

	gosqlite "github.com/glebarez/go-sqlite"
)

// driverName is the database/sql name of immediateDriver.
const driverName = "sqlite-immediate"

// immediateParameter asks for transactions that take the write lock at
// BEGIN. Such a transaction waits for busy_timeout when another one writes.
// A deferred transaction that reads first and then writes fails at once.
const immediateParameter = "_txlock=immediate"

func init() {
	sql.Register(driverName, immediateDriver{&gosqlite.Driver{}})
}

// immediateDriver applies immediateParameter. The glebarez driver skips it
// without an error when the DSN also sets _time_format.
type immediateDriver struct {
	driver.Driver
}

func (wrapped immediateDriver) Open(dsn string) (driver.Conn, error) {
	opened, err := wrapped.Driver.Open(dsn)
	if err != nil || !strings.Contains(dsn, immediateParameter) {
		return opened, err
	}
	connection, ok := opened.(sqliteConnection)
	if !ok {
		_ = opened.Close()
		return nil, fmt.Errorf("sqlite driver connection %T lacks context methods", opened)
	}
	return immediateConnection{connection}, nil
}

// sqliteConnection lists what database/sql uses of a driver connection.
type sqliteConnection interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
}

type immediateConnection struct {
	sqliteConnection
}

func (connection immediateConnection) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if options.ReadOnly {
		return connection.sqliteConnection.BeginTx(ctx, options)
	}
	if err := connection.run("begin immediate"); err != nil {
		return nil, err
	}
	return immediateTransaction{connection}, nil
}

// run executes a transaction statement. Canceling one midway would leave the
// connection in an unknown state, so it ignores the caller's context, as the
// driver does.
func (connection immediateConnection) run(statement string) error {
	_, err := connection.ExecContext(context.Background(), statement, nil)
	return err
}

type immediateTransaction struct {
	connection immediateConnection
}

func (transaction immediateTransaction) Commit() error {
	return transaction.connection.run("commit")
}

func (transaction immediateTransaction) Rollback() error {
	return transaction.connection.run("rollback")
}
