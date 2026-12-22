// Package store keeps items in SQLite and file contents next to it on disk.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // database driver
)

// Kinds of items.
const (
	KindText  = "text"
	KindLink  = "link"
	KindImage = "image"
	KindFile  = "file"
)

// ErrNotFound means there is no item with that ID.
var ErrNotFound = errors.New("item not found")

// Item is one saved thing. Text holds the text or the URL; Filename, Mime and
// Size are only set for images and files.
type Item struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Text     string `json:"text,omitempty"`
	Title    string `json:"title,omitempty"`
	Filename string `json:"filename,omitempty"`
	Mime     string `json:"mime,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Pinned   bool   `json:"pinned"`
	// Created is in Unix milliseconds
	Created int64 `json:"created"`
}

// Store is safe for concurrent use.
type Store struct {
	db    *sql.DB
	blobs string
}

const schema = `
CREATE TABLE IF NOT EXISTS items (
	id       TEXT PRIMARY KEY,
	kind     TEXT NOT NULL,
	text     TEXT NOT NULL DEFAULT '',
	title    TEXT NOT NULL DEFAULT '',
	filename TEXT NOT NULL DEFAULT '',
	mime     TEXT NOT NULL DEFAULT '',
	size     INTEGER NOT NULL DEFAULT 0,
	pinned   INTEGER NOT NULL DEFAULT 0,
	created  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS items_order ON items (pinned DESC, created DESC);
`

const columns = "id, kind, text, title, filename, mime, size, pinned, created"

// Open opens the store in dir, creating it when needed.
func Open(dir string) (*Store, error) {
	blobs := filepath.Join(dir, "blobs")
	if err := os.MkdirAll(blobs, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	// Uploads that were cut off by a crash
	leftovers, err := filepath.Glob(filepath.Join(blobs, "*.tmp"))
	if err != nil {
		return nil, err
	}
	for _, f := range leftovers {
		if err := os.Remove(f); err != nil {
			return nil, err
		}
	}

	db, err := sql.Open("sqlite", filepath.Join(dir, "stash.db")+
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)")
	if err != nil {
		return nil, err
	}
	// One connection: SQLite has a single writer anyway
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("prepare database: %w", err)
	}
	return &Store{db: db, blobs: blobs}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Ping reports whether the database answers.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	return s.db.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}

// AddText saves a text or link.
func (s *Store) AddText(ctx context.Context, kind, text, title string) (Item, error) {
	return s.insert(ctx, Item{ID: rand.Text(), Kind: kind, Text: text, Title: title})
}

// AddFile saves the contents of r as an image or file.
func (s *Store) AddFile(ctx context.Context, kind, filename, mime string, r io.Reader) (Item, error) {
	it := Item{ID: rand.Text(), Kind: kind, Filename: filename, Mime: mime}
	path := s.path(it.ID)
	size, err := writeFile(path, r)
	if err != nil {
		return Item{}, err
	}
	it.Size = size
	it, err = s.insert(ctx, it)
	if err != nil {
		_ = os.Remove(path)
	}
	return it, err
}

// writeFile writes to a temporary name first, so path is always complete.
func writeFile(path string, r io.Reader) (size int64, err error) {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- named by us
	if err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if size, err = io.Copy(f, r); err != nil {
		return 0, err
	}
	if err = f.Sync(); err != nil {
		return 0, err
	}
	if err = f.Close(); err != nil {
		return 0, err
	}
	return size, os.Rename(tmp, path)
}

func (s *Store) insert(ctx context.Context, it Item) (Item, error) {
	it.Created = time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO items ("+columns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
		it.ID, it.Kind, it.Text, it.Title, it.Filename, it.Mime, it.Size, it.Pinned, it.Created)
	return it, err
}

// Query selects items for List. Empty fields match everything.
type Query struct {
	Kind   string
	Search string
	Limit  int
}

// List returns pinned items first, then the newest.
func (s *Store) List(ctx context.Context, q Query) ([]Item, error) {
	like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q.Search) + "%"
	rows, err := s.db.QueryContext(ctx, "SELECT "+columns+` FROM items
		WHERE (? = '' OR kind = ?)
		AND (text LIKE ? ESCAPE '\' OR title LIKE ? ESCAPE '\' OR filename LIKE ? ESCAPE '\')
		ORDER BY pinned DESC, created DESC, rowid DESC LIMIT ?`,
		q.Kind, q.Kind, like, like, like, q.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		it, err := scan(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// Get returns one item.
func (s *Store) Get(ctx context.Context, id string) (Item, error) {
	it, err := scan(s.db.QueryRowContext(ctx, "SELECT "+columns+" FROM items WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	return it, err
}

func scan(row interface{ Scan(...any) error }) (Item, error) {
	var it Item
	err := row.Scan(&it.ID, &it.Kind, &it.Text, &it.Title, &it.Filename, &it.Mime,
		&it.Size, &it.Pinned, &it.Created)
	return it, err
}

// OpenFile opens the contents of an image or file.
func (s *Store) OpenFile(ctx context.Context, id string) (Item, *os.File, error) {
	// Looking the item up first also means only known IDs become paths
	it, err := s.Get(ctx, id)
	if err != nil {
		return Item{}, nil, err
	}
	if it.Kind != KindImage && it.Kind != KindFile {
		return Item{}, nil, ErrNotFound
	}
	f, err := os.Open(s.path(it.ID))
	return it, f, err
}

// SetPinned pins or unpins an item.
func (s *Store) SetPinned(ctx context.Context, id string, pinned bool) error {
	return s.change(ctx, "UPDATE items SET pinned = ? WHERE id = ?", pinned, id)
}

// SetTitle sets an item's title.
func (s *Store) SetTitle(ctx context.Context, id, title string) error {
	return s.change(ctx, "UPDATE items SET title = ? WHERE id = ?", title, id)
}

// Delete removes an item and its contents.
func (s *Store) Delete(ctx context.Context, id string) error {
	if err := s.change(ctx, "DELETE FROM items WHERE id = ?", id); err != nil {
		return err
	}
	if err := os.Remove(s.path(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Store) change(ctx context.Context, query string, args ...any) error {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) path(id string) string { return filepath.Join(s.blobs, id) }
