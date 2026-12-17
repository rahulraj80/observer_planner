package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/marmutapp/superbased-observer/internal/platform/sqlitedsn"
)

// Lifeline is one connection the daemon keeps open on its database for as
// long as it runs, and never uses for ordinary work.
//
// It exists because of the 2026-12-08 incident
// (notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md): the
// database file was deleted under a running daemon, and the data survived
// only because some pooled connections happened to stay open for six days.
// A pool closes idle connections, so that was luck. The lifeline makes it a
// property: while the daemon lives, the database it opened stays reachable
// through this connection whatever happens to the file's name, and
// SnapshotInto writes a consistent copy of it somewhere else.
//
// The connection is read-only and idle, so it holds no lock and never
// delays a writer or a checkpoint.
type Lifeline struct {
	pool *sql.DB
	conn *sql.Conn
}

// lifelineBusyTimeout bounds how long the lifeline waits for a lock when it
// is finally used. It is used once, in an emergency, so it can be patient.
const lifelineBusyTimeout = 30 * time.Second

// OpenLifeline opens the lifeline on the database at path, which must
// exist: a lifeline never creates a database.
func OpenLifeline(ctx context.Context, path string) (*Lifeline, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("db.OpenLifeline: %w", err)
	}
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(%d)", sqlitedsn.Escape(path), lifelineBusyTimeout.Milliseconds())
	pool, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("db.OpenLifeline: %w", err)
	}
	// One connection, never retired: the whole point is that it stays open.
	pool.SetMaxOpenConns(1)
	pool.SetConnMaxIdleTime(0)
	pool.SetConnMaxLifetime(0)
	conn, err := pool.Conn(ctx)
	if err != nil {
		_ = pool.Close()
		return nil, fmt.Errorf("db.OpenLifeline: %w", err)
	}
	l := &Lifeline{pool: pool, conn: conn}
	// SQLite opens the file lazily; read something so the handle exists now.
	if _, err := l.Tables(ctx); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("db.OpenLifeline: %w", err)
	}
	return l, nil
}

// Tables returns how many tables the database behind the lifeline has. A
// real node database has many; zero means the lifeline is on an empty file.
func (l *Lifeline) Tables(ctx context.Context) (int, error) {
	var n int
	if err := l.conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table'").Scan(&n); err != nil {
		return 0, fmt.Errorf("db.Lifeline.Tables: %w", err)
	}
	return n, nil
}

// Bytes returns the size of the database behind the lifeline.
func (l *Lifeline) Bytes(ctx context.Context) (int64, error) {
	var size, count int64
	if err := l.conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&size); err != nil {
		return 0, fmt.Errorf("db.Lifeline.Bytes: %w", err)
	}
	if err := l.conn.QueryRowContext(ctx, "PRAGMA page_count").Scan(&count); err != nil {
		return 0, fmt.Errorf("db.Lifeline.Bytes: %w", err)
	}
	return size * count, nil
}

// SnapshotInto writes a consistent copy of the database behind the lifeline
// to dest, through SQLite itself (VACUUM INTO), so it is correct while
// other connections write and it works when the database's own file name
// is gone. dest must not exist; its directory must. The copy is readable
// by this user only.
func (l *Lifeline) SnapshotInto(ctx context.Context, dest string) error {
	if l == nil {
		return errors.New("db.Lifeline.SnapshotInto: no lifeline")
	}
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("db.Lifeline.SnapshotInto: %s already exists", dest)
	}
	if _, err := os.Stat(filepath.Dir(dest)); err != nil {
		return fmt.Errorf("db.Lifeline.SnapshotInto: %w", err)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, privateFileMode)
	if err != nil {
		return fmt.Errorf("db.Lifeline.SnapshotInto: %w", err)
	}
	_ = f.Close()
	if _, err := l.conn.ExecContext(ctx, "VACUUM INTO ?", dest); err != nil {
		_ = os.Remove(dest)
		return fmt.Errorf("db.Lifeline.SnapshotInto: %w", err)
	}
	return RestrictFileMode(dest)
}

// Close releases the lifeline. After it the database is reachable only by
// its file name again.
func (l *Lifeline) Close() error {
	if l == nil {
		return nil
	}
	cerr := l.conn.Close()
	if perr := l.pool.Close(); cerr == nil {
		cerr = perr
	}
	return cerr
}
