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
	q            *db.Queries
	blob         storage.Blob
	vk           *realtime.Valkey
	log          *slog.Logger
	key          []byte // HMAC key of the unlock cookie
	trustedProxy string // TRUSTED_PROXY, for the client IP
	secure       bool   // set Secure on the cookie (HTTPS deployments)
}

// NewPublic returns the public link handler. secret is the server's JWT secret; the cookie key is derived from it.
func NewPublic(pool *pgxpool.Pool, blob storage.Blob, vk *realtime.Valkey, log *slog.Logger, secret []byte, trustedProxy string, secure bool) http.Handler {
	k := sha256.Sum256(append([]byte("syncvault public-link unlock\x00"), secret...))
	p := &Public{q: db.New(pool), blob: blob, vk: vk, log: log, key: k[:], trustedProxy: trustedProxy, secure: secure}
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
	ok, err := auth.Allow(r.Context(), p.vk, "rl:ip:"+auth.ClientIP(r.Context(), p.trustedProxy, r.RemoteAddr, r.Header)+":"+what, limit)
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
/* The colours of web/src/index.css; follows the device. */
:root{color-scheme:light dark;--fg:light-dark(#1d2623,#eef2f0);--muted:light-dark(#5f6d68,#95a39e);--line:light-dark(#e2e8e5,#2a3531);--pine:light-dark(#14463a,#2b7a64);--link:light-dark(#14463a,#95ccb9);--ring:light-dark(#14463a,#f6b73c)}
*{box-sizing:border-box}
body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;font-size:15px;line-height:1.5;margin:0;background:light-dark(#edf2ef,#141b19);color:var(--fg)}
main{max-width:40rem;margin:clamp(1rem,8vh,4rem) auto;padding:1.5rem 1.75rem 1.75rem;background:light-dark(#fff,#1d2623);border-radius:.75rem}
.brand{display:flex;align-items:center;gap:.6rem;margin:0 0 1.5rem;font-weight:600;font-size:1rem}.brand svg{width:1.75rem;height:1.75rem}
h1{display:flex;align-items:center;gap:.75rem;font-size:1.5rem;line-height:1.3;font-weight:700;letter-spacing:-.01em;margin:0 0 1rem;overflow-wrap:anywhere}
.tile{flex:none;width:2.5rem;height:2.5rem}
a{color:var(--link)}a:focus-visible,.btn:focus-visible,input:focus-visible{outline:2px solid var(--ring);outline-offset:2px}
.btn{display:inline-flex;align-items:center;min-height:2.75rem;padding:0 1.25rem;border-radius:10px;background:var(--pine);color:#fff;font:inherit;font-weight:500;text-decoration:none;border:0;cursor:pointer}.btn:hover{background:light-dark(#0e352b,#236753)}
ul{list-style:none;padding:0;margin:0}li{display:flex;justify-content:space-between;align-items:center;gap:1rem;padding:.625rem 0}li+li{border-top:1px solid var(--line)}
li a{display:flex;align-items:center;gap:.75rem;min-width:0;overflow-wrap:anywhere;color:var(--fg);text-decoration:none}li a:hover{text-decoration:underline}li .tile{width:2.25rem;height:2.25rem}
.meta{color:var(--muted);font-size:.8125rem;white-space:nowrap;font-variant-numeric:tabular-nums}p.meta{white-space:normal;margin:0 0 1.25rem}
.back{display:inline-block;margin:0 0 1rem;font-size:.875rem}
label{font-weight:500;font-size:.875rem}
input{font:inherit;font-size:1rem;height:2.75rem;padding:0 .75rem;border:1px solid light-dark(#84918c,#66766f);border-radius:10px;width:100%;background:light-dark(#fff,#141b19);color:inherit;margin:.375rem 0 1rem}
.err{color:light-dark(#b3403a,#e58f89);margin:-.5rem 0 1rem}
@media(max-width:30rem){main{margin:0;border-radius:0;min-height:100vh}li{flex-direction:column;align-items:flex-start;gap:.25rem}}
</style></head><body><main>
<svg width="0" height="0" style="position:absolute" aria-hidden="true"><symbol id="d" viewBox="0 0 40 40"><path d="M0 0h30l10 10v30H0z" fill="#f6b73c"/><path transform="translate(8 8)" fill="none" stroke="#14211d" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/></symbol><symbol id="f" viewBox="0 0 40 40"><path d="M0 0h30l10 10v30H0z" fill="#8cc4ea"/><path transform="translate(8 8)" fill="none" stroke="#14211d" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7ZM14 2v4a2 2 0 0 0 2 2h4"/></symbol></svg>
<p class="brand"><svg viewBox="0 0 48 48" aria-hidden="true"><rect width="48" height="48" rx="11" fill="#14463a"/><path d="M11 17a3 3 0 0 1 3-3h7l4 4h9a3 3 0 0 1 3 3v11a3 3 0 0 1-3 3H14a3 3 0 0 1-3-3z" fill="#fff"/><circle cx="24" cy="26" r="3" fill="#f6b73c"/><path d="M22.8 27h2.4l.8 5h-4z" fill="#f6b73c"/></svg>SyncVault</p>
{{if .Locked}}
<h1>This link is password protected</h1>
<form method="post" action="/s/{{.Token}}/unlock">
<label for="password">Password</label>
<input id="password" name="password" type="password" autocomplete="current-password" required autofocus>
{{if .Wrong}}<p class="err" role="alert">That password is not correct.</p>{{end}}
<button class="btn" type="submit">Open</button>
</form>
{{else if .File.IsDir}}
<h1>{{.File.Name}}</h1>
{{if .Up}}<a class="back" href="{{.Up}}">Back</a>{{end}}
{{if .Entries}}<ul>
{{range .Entries}}<li>{{if .IsDir}}<a href="/s/{{$.Token}}?f={{.ID}}"><svg class="tile" aria-hidden="true"><use href="#d"/></svg>{{.Name}}</a><span class="meta">{{.Modified}}</span>{{else}}<a href="/s/{{$.Token}}?f={{.ID}}&amp;dl=1" download><svg class="tile" aria-hidden="true"><use href="#f"/></svg>{{.Name}}</a><span class="meta">{{.Size}} · {{.Modified}}</span>{{end}}</li>
{{end}}</ul>{{else}}<p>This folder is empty.</p>{{end}}
{{else}}
<h1><svg class="tile" aria-hidden="true"><use href="#f"/></svg>{{.File.Name}}</h1>
<p class="meta">{{.File.Size}} · modified {{.File.Modified}}</p>
<form method="get" action="/s/{{.Token}}"><input type="hidden" name="f" value="{{.File.ID}}"><input type="hidden" name="dl" value="1"><button class="btn" type="submit">Download</button></form>
{{end}}
</main></body></html>
`))
