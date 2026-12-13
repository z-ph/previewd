package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/z-ph/previewd/internal/spec"

	_ "modernc.org/sqlite" // registers the pure-Go "sqlite" driver
)

// ErrNotFound is returned when no preview exists for a pull request or host.
var ErrNotFound = errors.New("preview not found")

// Store keeps previews in one SQLite file. It is safe for concurrent use.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Option configures a Store.
type Option func(*Store)

// WithClock overrides the time source used for CreatedAt/UpdatedAt.
func WithClock(now func() time.Time) Option { return func(s *Store) { s.now = now } }

// Open opens (creating if needed) the database at path and migrates it to the
// current schema. Use ":memory:" for a throwaway database.
func Open(ctx context.Context, path string, opts ...Option) (*Store, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	// Take the write lock when a transaction starts, so a read-then-write
	// transaction cannot fail half-way with SQLITE_BUSY on lock upgrade.
	q.Set("_txlock", "immediate")
	if path != ":memory:" {
		q.Add("_pragma", "journal_mode(WAL)")
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	// One connection serialises writers (no SQLITE_BUSY) and keeps a
	// ":memory:" database alive; previewd's load is a few writes a minute.
	// The price: a goroutine that holds the connection (open *sql.Rows or
	// *sql.Tx) and then issues another query on s.db deadlocks. Methods
	// here never nest queries; keep it that way.
	db.SetMaxOpenConns(1)
	db.SetConnMaxIdleTime(0)
	db.SetConnMaxLifetime(0)

	s := &Store{db: db, now: time.Now}
	for _, o := range opts {
		o(s)
	}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// migrations[i] moves the schema from user_version i to i+1. Append only.
var migrations = []string{
	`CREATE TABLE previews (
		owner      TEXT    NOT NULL,
		repo       TEXT    NOT NULL,
		number     INTEGER NOT NULL,
		head_sha   TEXT    NOT NULL DEFAULT '',
		status     TEXT    NOT NULL,
		host       TEXT    NOT NULL DEFAULT '',
		url        TEXT    NOT NULL DEFAULT '',
		error      TEXT    NOT NULL DEFAULT '',
		comment_id INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (owner, repo, number)
	);
	CREATE UNIQUE INDEX previews_host ON previews (host) WHERE host != '';`,
	`ALTER TABLE previews ADD COLUMN approved_sha TEXT NOT NULL DEFAULT '';
	ALTER TABLE previews ADD COLUMN initialized INTEGER NOT NULL DEFAULT 0;`,
	`ALTER TABLE previews ADD COLUMN upstream TEXT NOT NULL DEFAULT '';
	ALTER TABLE previews ADD COLUMN retry INTEGER NOT NULL DEFAULT 0;`,
	`DELETE FROM previews WHERE status = 'blocked';
	ALTER TABLE previews DROP COLUMN comment_id;
	ALTER TABLE previews DROP COLUMN approved_sha;
	ALTER TABLE previews DROP COLUMN retry;
	ALTER TABLE previews ADD COLUMN pushed_at INTEGER NOT NULL DEFAULT 0;
	UPDATE previews SET pushed_at = updated_at;`,
}

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	var version int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this previewd (%d); upgrade previewd", version, len(migrations))
	}
	for i := version; i < len(migrations); i++ {
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
	}
	// PRAGMA does not take parameters; the value is an int we control.
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations))); err != nil {
		return err
	}
	return tx.Commit()
}

const columns = `owner, repo, number, head_sha, status, host, url, error, initialized, upstream, pushed_at, created_at, updated_at`

type scanner interface{ Scan(dest ...any) error }

func scan(row scanner) (spec.Preview, error) {
	var (
		p                        spec.Preview
		status                   string
		pushed, created, updated int64
	)
	err := row.Scan(&p.Ref.Repo.Owner, &p.Ref.Repo.Name, &p.Ref.Number, &p.HeadSHA, &status,
		&p.Host, &p.URL, &p.Error, &p.Initialized, &p.Upstream, &pushed, &created, &updated)
	if err != nil {
		return spec.Preview{}, err
	}
	p.Status = spec.Status(status)
	p.PushedAt = time.UnixMilli(pushed).UTC()
	p.CreatedAt = time.UnixMilli(created).UTC()
	p.UpdatedAt = time.UnixMilli(updated).UTC()
	return p, nil
}

// Get returns the preview for ref, or ErrNotFound.
func (s *Store) Get(ctx context.Context, ref spec.PRRef) (spec.Preview, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM previews WHERE owner = ? AND repo = ? AND number = ?`,
		ref.Repo.Owner, ref.Repo.Name, ref.Number)
	p, err := scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return spec.Preview{}, ErrNotFound
	}
	if err != nil {
		return spec.Preview{}, fmt.Errorf("get %v: %w", ref, err)
	}
	return p, nil
}

// Put inserts or replaces the preview for p.Ref. Hosts are stored
// normalised (spec.NormalizeHost) and must be unique across previews. CreatedAt is kept from the
// existing row (or set to now on insert); UpdatedAt is always set to now. It
// returns the preview as stored.
func (s *Store) Put(ctx context.Context, p spec.Preview) (spec.Preview, error) {
	if !p.Status.Valid() {
		return spec.Preview{}, fmt.Errorf("put %v: invalid status %q", p.Ref, p.Status)
	}
	p.Host = spec.NormalizeHost(p.Host)
	now := s.now().UTC().Truncate(time.Millisecond)
	row := s.db.QueryRowContext(ctx, `
		INSERT INTO previews (`+columns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (owner, repo, number) DO UPDATE SET
			head_sha = excluded.head_sha, status = excluded.status, host = excluded.host,
			url = excluded.url, error = excluded.error, initialized = excluded.initialized,
			upstream = excluded.upstream, pushed_at = excluded.pushed_at,
			updated_at = excluded.updated_at
		RETURNING `+columns,
		p.Ref.Repo.Owner, p.Ref.Repo.Name, p.Ref.Number, p.HeadSHA, string(p.Status),
		p.Host, p.URL, p.Error, p.Initialized, p.Upstream, p.PushedAt.UnixMilli(), now.UnixMilli(), now.UnixMilli())
	stored, err := scan(row)
	if err != nil {
		return spec.Preview{}, fmt.Errorf("put %v: %w", p.Ref, err)
	}
	return stored, nil
}

// Delete removes the preview for ref. Deleting a missing preview is not an
// error.
func (s *Store) Delete(ctx context.Context, ref spec.PRRef) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM previews WHERE owner = ? AND repo = ? AND number = ?`,
		ref.Repo.Owner, ref.Repo.Name, ref.Number)
	if err != nil {
		return fmt.Errorf("delete %v: %w", ref, err)
	}
	return nil
}

// List returns all previews ordered by repository and pull request number.
func (s *Store) List(ctx context.Context) ([]spec.Preview, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM previews ORDER BY owner, repo, number`)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	defer rows.Close()
	var out []spec.Preview
	for rows.Next() {
		p, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("list: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	return out, nil
}

// ByHost returns the preview that owns host (compared after
// spec.NormalizeHost), or ErrNotFound.
func (s *Store) ByHost(ctx context.Context, host string) (spec.Preview, error) {
	host = spec.NormalizeHost(host)
	if host == "" {
		return spec.Preview{}, ErrNotFound
	}
	p, err := scan(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM previews WHERE host = ?`, host))
	if errors.Is(err, sql.ErrNoRows) {
		return spec.Preview{}, ErrNotFound
	}
	if err != nil {
		return spec.Preview{}, fmt.Errorf("get host %q: %w", host, err)
	}
	return p, nil
}
