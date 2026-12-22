// Package store keeps items in SQLite and file contents next to it on disk.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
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

// Item is one saved thing. Text holds the text or the URL. Filename, Mime and
// Size are set for images and files, and for links to a picture or video that
// a copy was saved of.
type Item struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Text     string `json:"text,omitempty"`
	Title    string `json:"title,omitempty"`
	Filename string `json:"filename,omitempty"`
	Mime     string `json:"mime,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Pinned   bool   `json:"pinned"`
	// Tags are sorted, and never nil
	Tags []string `json:"tags"`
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
CREATE TABLE IF NOT EXISTS tags (
	item_id TEXT NOT NULL REFERENCES items (id) ON DELETE CASCADE,
	tag     TEXT NOT NULL,
	PRIMARY KEY (item_id, tag)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS tags_tag ON tags (tag);
`

const (
	columns = "id, kind, text, title, filename, mime, size, pinned, created"
	// What scan reads: the columns and the tags as a JSON list
	selectItems = "SELECT " + columns + `,
		(SELECT json_group_array(tag ORDER BY tag) FROM tags WHERE item_id = id)
		FROM items `
)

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
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)&_pragma=foreign_keys(ON)")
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

// AttachFile saves the contents of r with an existing item.
func (s *Store) AttachFile(ctx context.Context, id, filename, mime string, r io.Reader) error {
	path := s.path(id)
	size, err := writeFile(path, r)
	if err != nil {
		return err
	}
	err = s.change(ctx, "UPDATE items SET filename = ?, mime = ?, size = ? WHERE id = ?", filename, mime, size, id)
	if err != nil {
		// Also when the item was deleted in the meantime
		_ = os.Remove(path)
	}
	return err
}

func (s *Store) insert(ctx context.Context, it Item) (Item, error) {
	it.Created = time.Now().UnixMilli()
	it.Tags = []string{}
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO items ("+columns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
		it.ID, it.Kind, it.Text, it.Title, it.Filename, it.Mime, it.Size, it.Pinned, it.Created)
	return it, err
}

// Query selects items for List. Empty fields match everything. The image kind
// includes links to pictures.
type Query struct {
	Kind   string
	Tag    string
	Search string
	Limit  int
}

// List returns pinned items first, then the newest.
func (s *Store) List(ctx context.Context, q Query) ([]Item, error) {
	like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q.Search) + "%"
	rows, err := s.db.QueryContext(ctx, selectItems+`
		WHERE (?1 = '' OR kind = ?1 OR (?1 = 'image' AND mime LIKE 'image/%'))
		AND (?2 = '' OR id IN (SELECT item_id FROM tags WHERE tag = ?2))
		AND (text LIKE ?3 ESCAPE '\' OR title LIKE ?3 ESCAPE '\' OR filename LIKE ?3 ESCAPE '\'
			OR id IN (SELECT item_id FROM tags WHERE tag LIKE ?3 ESCAPE '\'))
		ORDER BY pinned DESC, created DESC, rowid DESC LIMIT ?4`,
		q.Kind, q.Tag, like, q.Limit)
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
	it, err := scan(s.db.QueryRowContext(ctx, selectItems+"WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	return it, err
}

func scan(row interface{ Scan(...any) error }) (Item, error) {
	var it Item
	var tags []byte
	err := row.Scan(&it.ID, &it.Kind, &it.Text, &it.Title, &it.Filename, &it.Mime,
		&it.Size, &it.Pinned, &it.Created, &tags)
	if err != nil {
		return it, err
	}
	return it, json.Unmarshal(tags, &it.Tags)
}

// TagCount is a tag and how many items have it.
type TagCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

// Tags returns every tag in use, by name.
func (s *Store) Tags(ctx context.Context) ([]TagCount, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT tag, COUNT(*) FROM tags GROUP BY tag ORDER BY tag")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tags := []TagCount{}
	for rows.Next() {
		var t TagCount
		if err := rows.Scan(&t.Tag, &t.Count); err != nil {
			return nil, err
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}

// AddTags adds tags to an item, which may already have some of them.
func (s *Store) AddTags(ctx context.Context, id string, tags []string) error {
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	list, err := json.Marshal(tags)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		"INSERT OR IGNORE INTO tags (item_id, tag) SELECT items.id, value FROM items, json_each(?) WHERE items.id = ?",
		string(list), id)
	return err
}

// RemoveTag removes a tag from an item.
func (s *Store) RemoveTag(ctx context.Context, id, tag string) error {
	return s.change(ctx, "DELETE FROM tags WHERE item_id = ? AND tag = ?", id, tag)
}

// OpenFile opens the file of an item that has one.
func (s *Store) OpenFile(ctx context.Context, id string) (Item, *os.File, error) {
	// Looking the item up first also means only known IDs become paths
	it, err := s.Get(ctx, id)
	if err != nil {
		return Item{}, nil, err
	}
	if it.Mime == "" {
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
