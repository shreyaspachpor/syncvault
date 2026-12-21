package links

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shreyaspachpor/syncvault/pkg/compress"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/metrics"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
	"github.com/shreyaspachpor/syncvault/server/internal/storage"
)

const (
	// downloadLimit is public-link downloads per minute per IP (spec).
	downloadLimit = 30
	// unlockLimit is password attempts per minute per IP.
	unlockLimit = 10
	// unlockTTL is how long a correct password keeps a link unlocked in that browser.
	unlockTTL = time.Hour
	// tokenLen is the length of a token: 32 bytes in unpadded base64url.
	tokenLen = 43
)

// Public serves GET /s/{token} and POST /s/{token}/unlock: plain HTML, no login, no JavaScript. Anything the link
// does not allow (unknown, revoked, expired, used up, deleted, outside the shared folder) is a bare 404.
type Public struct {
	q      *db.Queries
	blob   storage.Blob
	vk     *realtime.Valkey
	log    *slog.Logger
	key    []byte // HMAC key of the unlock cookie
	secure bool   // set Secure on the cookie (HTTPS deployments)
}

// NewPublic returns the public link handler. secret is the server's JWT secret; the cookie key is derived from it.
func NewPublic(pool *pgxpool.Pool, blob storage.Blob, vk *realtime.Valkey, log *slog.Logger, secret []byte, secure bool) http.Handler {
	k := sha256.Sum256(append([]byte("syncvault public-link unlock\x00"), secret...))
	p := &Public{q: db.New(pool), blob: blob, vk: vk, log: log, key: k[:], secure: secure}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s/{token}", p.page)
	mux.HandleFunc("POST /s/{token}/unlock", p.unlock)
	return mux
}

func notFound(w http.ResponseWriter) {
	http.Error(w, "Not found", http.StatusNotFound)
}

// headers keeps the page private and inert: the token is in the URL, so no referrer and no caching.
func headers(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
}

func (p *Public) link(ctx context.Context, token string) (db.GetUsableLinkRow, bool) {
	if len(token) != tokenLen || strings.Trim(token, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
		return db.GetUsableLinkRow{}, false
	}
	l, err := p.q.GetUsableLink(ctx, HashToken(token))
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			p.log.ErrorContext(ctx, "public link lookup failed", "err", err)
		}
		return l, false
	}
	return l, true
}

func (p *Public) mac(linkID string, exp int64) string {
	m := hmac.New(sha256.New, p.key)
	_, _ = fmt.Fprintf(m, "%s|%d", linkID, exp)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// unlocked reports whether the request carries a valid unlock cookie for the link.
func (p *Public) unlocked(r *http.Request, linkID string) bool {
	c, err := r.Cookie("sv_link")
	if err != nil {
		return false
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 3 || parts[0] != linkID {
		return false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	return hmac.Equal([]byte(parts[2]), []byte(p.mac(linkID, exp)))
}

func (p *Public) allow(w http.ResponseWriter, r *http.Request, what string, limit int) bool {
	ok, err := auth.Allow(r.Context(), p.vk, "rl:ip:"+auth.PeerIP(r.RemoteAddr)+":"+what, limit)
	if err != nil {
		p.log.ErrorContext(r.Context(), "rate limiter unavailable", "err", err)
		http.Error(w, "Temporarily unavailable", http.StatusServiceUnavailable)
		return false
	}
	if !ok {
		http.Error(w, "Too many requests, try again in a minute", http.StatusTooManyRequests)
		return false
	}
	return true
}

func (p *Public) unlock(w http.ResponseWriter, r *http.Request) {
	headers(w)
	token := r.PathValue("token")
	l, ok := p.link(r.Context(), token)
	if !ok {
		notFound(w)
		return
	}
	if l.PasswordHash == nil {
		http.Redirect(w, r, "/s/"+token, http.StatusSeeOther) //nolint:gosec // token was validated by link(): a local /s/ path
		return
	}
	if !p.allow(w, r, "unlock", unlockLimit) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if !auth.VerifyPassword(*l.PasswordHash, r.PostFormValue("password")) {
		w.WriteHeader(http.StatusUnauthorized)
		p.render(w, view{Title: "Password required", Token: token, Locked: true, Wrong: true})
		return
	}
	exp := time.Now().Add(unlockTTL).Unix()
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure follows WEB_ORIGIN's scheme: dev serves plain http
		Name: "sv_link", Value: fmt.Sprintf("%s.%d.%s", l.ID.String(), exp, p.mac(l.ID.String(), exp)),
		Path: "/s/" + token, MaxAge: int(unlockTTL.Seconds()), HttpOnly: true, Secure: p.secure, SameSite: http.SameSiteLaxMode,
	})
	next := "/s/" + token
	if !l.FileInfo.IsDir { // the password was asked for this one file: start its download
		next += "?dl=1"
	}
	http.Redirect(w, r, next, http.StatusSeeOther) //nolint:gosec // token was validated by link(): a local /s/ path
}

// target is the item a request asks for: the linked item, or (?f=) something inside a linked folder.
func (p *Public) target(ctx context.Context, l db.GetUsableLinkRow, fid string) (db.FileInfo, bool) {
	root := l.FileInfo
	if fid == "" || fid == root.ID.String() {
		return root, true
	}
	var id pgtype.UUID
	if id.Scan(fid) != nil || !root.IsDir {
		return db.FileInfo{}, false
	}
	t, err := p.q.GetFileInfo(ctx, id)
	if err != nil || t.MountNamespaceID.Valid { // listings do not descend into mounts inside the linked folder
		return t, false
	}
	if root.MountNamespaceID.Valid { // a linked mount covers its whole shared namespace
		return t, t.NamespaceID == root.MountNamespaceID
	}
	if t.NamespaceID != root.NamespaceID {
		return t, false
	}
	in, err := p.q.IsInSubtree(ctx, db.IsInSubtreeParams{Folder: root.ID, Candidate: t.ID})
	return t, err == nil && in
}

func (p *Public) page(w http.ResponseWriter, r *http.Request) {
	headers(w)
	ctx := r.Context()
	token := r.PathValue("token")
	l, ok := p.link(ctx, token)
	if !ok {
		notFound(w)
		return
	}
	if l.PasswordHash != nil && !p.unlocked(r, l.ID.String()) {
		p.render(w, view{Title: "Password required", Token: token, Locked: true})
		return
	}
	t, ok := p.target(ctx, l, r.URL.Query().Get("f"))
	if !ok {
		notFound(w)
		return
	}
	if r.URL.Query().Get("dl") == "1" {
		if t.IsDir {
			notFound(w)
			return
		}
		p.download(w, r, l.ID, t)
		return
	}
	v := view{Title: t.Name, Token: token, File: entryOf(t)}
	if t.IsDir {
		ns, parent := t.NamespaceID, t.ID
		if t.MountNamespaceID.Valid {
			ns, parent = t.MountNamespaceID, pgtype.UUID{}
		}
		rows, err := p.q.ListFolder(ctx, db.ListFolderParams{NamespaceID: ns, ParentID: parent})
		if err != nil {
			p.log.ErrorContext(ctx, "public link listing failed", "err", err)
			http.Error(w, "Something went wrong", http.StatusInternalServerError)
			return
		}
		for _, e := range rows {
			if !e.MountNamespaceID.Valid {
				v.Entries = append(v.Entries, entryOf(e))
			}
		}
		if t.ID != l.FileInfo.ID {
			v.Up = "/s/" + token
			if t.ParentID.Valid && t.ParentID != l.FileInfo.ID {
				v.Up += "?f=" + t.ParentID.String()
			}
		}
	}
	p.render(w, v)
}

// download streams the current version, verifying each chunk's BLAKE3 hash. The download is counted (and the
// limit enforced) before the first byte; a chunk that fails mid-stream aborts the connection so the client
// sees a truncated transfer rather than a corrupt file.
func (p *Public) download(w http.ResponseWriter, r *http.Request, linkID pgtype.UUID, f db.FileInfo) {
	ctx := r.Context()
	if !p.allow(w, r, "link", downloadLimit) {
		return
	}
	n, err := p.q.CountDownload(ctx, linkID)
	if err != nil || n == 0 {
		if err != nil {
			p.log.ErrorContext(ctx, "count download failed", "err", err)
		}
		notFound(w)
		return
	}
	chunks, err := p.q.GetVersionChunks(ctx, db.GetVersionChunksParams{NamespaceID: f.NamespaceID, FileID: f.ID, VersionNo: f.CurrentVersion})
	if err != nil {
		p.log.ErrorContext(ctx, "download plan failed", "err", err)
		http.Error(w, "Something went wrong", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	h.Set("Content-Length", strconv.FormatInt(f.Size, 10))
	for _, c := range chunks {
		if err := p.writeChunk(ctx, w, c); err != nil {
			p.log.ErrorContext(ctx, "public download failed", "err", err)
			panic(http.ErrAbortHandler)
		}
	}
}

func (p *Public) writeChunk(ctx context.Context, w io.Writer, c db.GetVersionChunksRow) error {
	body, _, err := p.blob.Get(ctx, c.StorageKey)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	stored, err := io.ReadAll(io.LimitReader(body, 8<<20)) // a chunk is at most 4 MiB
	if err != nil {
		return err
	}
	metrics.BytesDownloaded.Add(float64(len(stored)))
	plain, err := compress.Decode(stored, c.Encoding)
	if err != nil {
		return err
	}
	if hashing.Sum(plain).String() != c.ChunkHash || int64(len(plain)) != c.Length {
		return fmt.Errorf("chunk %s failed verification", c.ChunkHash)
	}
	_, err = w.Write(plain)
	return err
}

type entry struct {
	ID, Name, Size, Modified string
	IsDir                    bool
}

func entryOf(f db.FileInfo) entry {
	e := entry{ID: f.ID.String(), Name: f.Name, IsDir: f.IsDir, Modified: f.ModifiedAt.Time.UTC().Format("2 Jan 2006")}
	if !f.IsDir {
		e.Size = humanSize(f.Size)
	}
	return e
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

type view struct {
	Title, Token, Up string
	Locked, Wrong    bool
	File             entry
	Entries          []entry
}

func (p *Public) render(w http.ResponseWriter, v view) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := pageTmpl.Execute(w, v); err != nil {
		p.log.Error("render public link page", "err", err)
	}
}

var pageTmpl = template.Must(template.New("page").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex"><title>{{.Title}} · SyncVault</title>
<style>
/* Graphite and teal, as in web/src/index.css; follows the device. */
:root{color-scheme:light dark}
body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;margin:0;background:light-dark(#f8f9f9,#191b1b);color:light-dark(#232626,#f0f1f1)}
main{max-width:40rem;margin:3rem auto;padding:1.5rem;background:light-dark(#fff,#232626);border:1px solid light-dark(#e5e6e6,#303333);border-radius:.75rem}
h1{font-size:1.25rem;margin:0 0 1rem;word-break:break-word}p.brand{color:light-dark(#686c6c,#979c9c);font-size:.85rem;margin:0 0 1.5rem}
a{color:light-dark(#284b63,#8cc0c2)}.btn{display:inline-block;padding:.6rem 1.1rem;border-radius:.5rem;background:#3c6e71;color:#fff;text-decoration:none;border:0;font:inherit;cursor:pointer}
ul{list-style:none;padding:0;margin:0}li{display:flex;justify-content:space-between;gap:1rem;padding:.6rem 0;border-top:1px solid light-dark(#e5e6e6,#303333)}
.meta{color:light-dark(#686c6c,#979c9c);font-size:.85rem;white-space:nowrap}input{font:inherit;padding:.55rem;border:1px solid light-dark(#d9d9d9,#474a4b);border-radius:.5rem;width:100%;box-sizing:border-box;margin:.5rem 0 1rem}
.err{color:light-dark(#b3403a,#e58f89)}
</style></head><body><main>
<p class="brand">Shared with SyncVault</p>
{{if .Locked}}
<h1>This link is password protected</h1>
<form method="post" action="/s/{{.Token}}/unlock">
<label for="password">Password</label>
<input id="password" name="password" type="password" autocomplete="current-password" required autofocus>
{{if .Wrong}}<p class="err" role="alert">That password is not correct.</p>{{end}}
<button class="btn" type="submit">Open</button>
</form>
{{else if .File.IsDir}}
<h1>📁 {{.File.Name}}</h1>
{{if .Up}}<p><a href="{{.Up}}">← Back</a></p>{{end}}
{{if .Entries}}<ul>
{{range .Entries}}<li>{{if .IsDir}}<a href="/s/{{$.Token}}?f={{.ID}}">📁 {{.Name}}</a><span class="meta">{{.Modified}}</span>{{else}}<a href="/s/{{$.Token}}?f={{.ID}}&amp;dl=1" download>{{.Name}}</a><span class="meta">{{.Size}} · {{.Modified}}</span>{{end}}</li>
{{end}}</ul>{{else}}<p>This folder is empty.</p>{{end}}
{{else}}
<h1>{{.File.Name}}</h1>
<p class="meta">{{.File.Size}} · modified {{.File.Modified}}</p>
<form method="get" action="/s/{{.Token}}"><input type="hidden" name="f" value="{{.File.ID}}"><input type="hidden" name="dl" value="1"><button class="btn" type="submit">Download</button></form>
{{end}}
</main></body></html>
`))
