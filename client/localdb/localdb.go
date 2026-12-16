// Package localdb is the client's state: what each path looked like when it was last in sync,
// change-log cursors per namespace, and upload sessions to resume after a crash.
package localdb

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	_ "modernc.org/sqlite" // pure-Go SQLite driver ("sqlite")
)

// Chunk is one chunk of a synced file version.
type Chunk struct {
	Hash   string `json:"h"`
	Offset int64  `json:"o"`
	Length int64  `json:"l"`
}

// Entry is a path's last synced state.
type Entry struct {
	Path      string // relative to the sync root, "/"-separated
	Namespace string
	FileID    string
	IsDir     bool
	Version   int64
	Size      int64
	MtimeNs   int64
	Hash      string // content hash (files)
	Chunks    []Chunk
}

// Upload is an upload session in flight for a path.
type Upload struct {
	Path      string
	SessionID string
	Size      int64
	MtimeNs   int64
}

// DB wraps the SQLite file.
type DB struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS entries (
  path TEXT PRIMARY KEY, namespace TEXT NOT NULL, file_id TEXT NOT NULL, is_dir INTEGER NOT NULL,
  version INTEGER NOT NULL, size INTEGER NOT NULL, mtime_ns INTEGER NOT NULL, hash TEXT NOT NULL, chunks TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS entries_file_id ON entries(file_id);
CREATE TABLE IF NOT EXISTS cursors (namespace TEXT PRIMARY KEY, last_seq INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS uploads (
  path TEXT PRIMARY KEY, session_id TEXT NOT NULL, size INTEGER NOT NULL, mtime_ns INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS mounts (file_id TEXT PRIMARY KEY, namespace TEXT NOT NULL);`

// Open opens (creating if needed) the database at path; ":memory:" works for tests.
func Open(path string) (*DB, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer; also keeps ":memory:" a single database
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("localdb: schema: %w", err)
	}
	return &DB{db: db}, nil
}

// Close closes the database.
func (d *DB) Close() error { return d.db.Close() }

const cols = `path, namespace, file_id, is_dir, version, size, mtime_ns, hash, chunks`

func scan(row interface{ Scan(...any) error }) (Entry, error) {
	var e Entry
	var chunks string
	if err := row.Scan(&e.Path, &e.Namespace, &e.FileID, &e.IsDir, &e.Version, &e.Size, &e.MtimeNs, &e.Hash, &chunks); err != nil {
		return e, err
	}
	return e, json.Unmarshal([]byte(chunks), &e.Chunks)
}

func (d *DB) one(q string, arg any) (Entry, bool, error) {
	e, err := scan(d.db.QueryRow(`SELECT `+cols+` FROM entries WHERE `+q, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, false, nil
	}
	return e, err == nil, err
}

// Get returns the entry for path.
func (d *DB) Get(path string) (Entry, bool, error) { return d.one(`path = ?`, path) }

// ByFileID returns the entry for a server file id.
func (d *DB) ByFileID(id string) (Entry, bool, error) { return d.one(`file_id = ?`, id) }

// Put inserts or replaces an entry.
func (d *DB) Put(e Entry) error {
	if e.Chunks == nil {
		e.Chunks = []Chunk{}
	}
	chunks, err := json.Marshal(e.Chunks)
	if err != nil {
		return err
	}
	_, err = d.db.Exec(`INSERT OR REPLACE INTO entries (`+cols+`) VALUES (?,?,?,?,?,?,?,?,?)`,
		e.Path, e.Namespace, e.FileID, e.IsDir, e.Version, e.Size, e.MtimeNs, e.Hash, string(chunks))
	return err
}

// DeleteTree deletes path and every entry below it.
func (d *DB) DeleteTree(path string) error {
	_, err := d.db.Exec(`DELETE FROM entries WHERE path = ? OR substr(path, 1, ?) = ?`, path, len(path)+1, path+"/")
	return err
}

// MoveTree renames path and everything below it.
func (d *DB) MoveTree(from, to string) error {
	_, err := d.db.Exec(`UPDATE entries SET path = ? || substr(path, ?) WHERE path = ? OR substr(path, 1, ?) = ?`,
		to, len(from)+1, from, len(from)+1, from+"/")
	return err
}

// All returns every entry, ordered by path (so parents come before children).
func (d *DB) All() ([]Entry, error) {
	rows, err := d.db.Query(`SELECT ` + cols + ` FROM entries ORDER BY path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Children returns the direct children of folder path ("" is the root).
func (d *DB) Children(path string) ([]Entry, error) {
	all, err := d.All()
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, e := range all {
		parent := ""
		if i := strings.LastIndexByte(e.Path, '/'); i >= 0 {
			parent = e.Path[:i]
		}
		if parent == path {
			out = append(out, e)
		}
	}
	return out, nil
}

// Cursor returns the last applied change-log seq for a namespace (0 if none).
func (d *DB) Cursor(ns string) (int64, error) {
	var seq int64
	err := d.db.QueryRow(`SELECT last_seq FROM cursors WHERE namespace = ?`, ns).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

// SetCursor stores a namespace's cursor.
func (d *DB) SetCursor(ns string, seq int64) error {
	_, err := d.db.Exec(`INSERT OR REPLACE INTO cursors (namespace, last_seq) VALUES (?, ?)`, ns, seq)
	return err
}

// GetUpload returns the session in flight for path.
func (d *DB) GetUpload(path string) (Upload, bool, error) {
	u := Upload{Path: path}
	err := d.db.QueryRow(`SELECT session_id, size, mtime_ns FROM uploads WHERE path = ?`, path).Scan(&u.SessionID, &u.Size, &u.MtimeNs)
	if errors.Is(err, sql.ErrNoRows) {
		return u, false, nil
	}
	return u, err == nil, err
}

// PutUpload records a session in flight.
func (d *DB) PutUpload(u Upload) error {
	_, err := d.db.Exec(`INSERT OR REPLACE INTO uploads (path, session_id, size, mtime_ns) VALUES (?,?,?,?)`,
		u.Path, u.SessionID, u.Size, u.MtimeNs)
	return err
}

// DeleteUpload forgets path's session.
func (d *DB) DeleteUpload(path string) error {
	_, err := d.db.Exec(`DELETE FROM uploads WHERE path = ?`, path)
	return err
}

// Mount is a folder entry that stands for a shared namespace, synced by that namespace's own engine.
type Mount struct {
	Path      string
	FileID    string
	Namespace string
}

// PutMount marks the folder entry fileID as a mount of namespace ns.
func (d *DB) PutMount(fileID, ns string) error {
	_, err := d.db.Exec(`INSERT OR REPLACE INTO mounts (file_id, namespace) VALUES (?, ?)`, fileID, ns)
	return err
}

// DeleteMount drops the mark (the entry itself is deleted separately).
func (d *DB) DeleteMount(fileID string) error {
	_, err := d.db.Exec(`DELETE FROM mounts WHERE file_id = ?`, fileID)
	return err
}

// Mounts returns every mount whose folder entry exists, by path.
func (d *DB) Mounts() ([]Mount, error) {
	rows, err := d.db.Query(`SELECT e.path, m.file_id, m.namespace FROM mounts m JOIN entries e ON e.file_id = m.file_id ORDER BY e.path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Mount
	for rows.Next() {
		var m Mount
		if err := rows.Scan(&m.Path, &m.FileID, &m.Namespace); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteBelow deletes every entry under folder path, keeping path itself.
func (d *DB) DeleteBelow(path string) error {
	_, err := d.db.Exec(`DELETE FROM entries WHERE substr(path, 1, ?) = ?`, len(path)+1, path+"/")
	return err
}
