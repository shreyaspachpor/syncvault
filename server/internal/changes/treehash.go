package changes

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/proto"

	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	"github.com/shreyaspachpor/syncvault/pkg/merkle"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/namespaces"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
)

// The cache is the Valkey hash merkle:{ns}: field "seq" is the namespace seq it was computed at, and one field
// per folder ("root" or the folder id) holds that folder's encoded GetTreeHashResponse. A cache whose seq is not
// the current one is ignored, so a computation racing a mutation can never serve a stale tree; every mutation
// also deletes the key (realtime.PublishChange).
const (
	seqField  = "seq"
	rootField = "root"
	cacheTTL  = 24 * time.Hour
)

// GetTreeHash implements SyncService.GetTreeHash.
func (s *Service) GetTreeHash(ctx context.Context, req *connect.Request[v1.GetTreeHashRequest]) (*connect.Response[v1.GetTreeHashResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := namespaces.Resolve(ctx, s.q, id.UserID, req.Msg.GetNamespaceId())
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	field := rootField
	if f := req.Msg.GetFolderId(); f != "" {
		var fid pgtype.UUID
		if fid.Scan(f) != nil {
			return nil, namespaces.NotFound()
		}
		field = fid.String()
	}
	ns := a.NamespaceID.String()
	seq, err := s.q.CurrentSeq(ctx, a.NamespaceID)
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	if out := s.cached(ctx, ns, seq, field); out != nil {
		return connect.NewResponse(out), nil
	}
	seq, folders, err := s.computeTree(ctx, a.NamespaceID)
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	s.store(ctx, ns, seq, folders)
	out, ok := folders[field]
	if !ok {
		return nil, namespaces.NotFound() // not a live folder of this namespace
	}
	return connect.NewResponse(out), nil
}

// cached returns the folder's response if the cache is at seq. A missing folder in a current cache is a miss
// too (the recomputation then answers NotFound), which keeps this path simple.
func (s *Service) cached(ctx context.Context, ns string, seq int64, field string) *v1.GetTreeHashResponse {
	c, err := s.vk.Client()
	if err != nil {
		return nil
	}
	vals, err := c.Do(ctx, c.B().Hmget().Key(realtime.MerkleKey(ns)).Field(seqField, field).Build()).ToArray()
	if err != nil || len(vals) != 2 {
		return nil
	}
	got, err1 := vals[0].ToString()
	raw, err2 := vals[1].ToString()
	if err1 != nil || err2 != nil || got != strconv.FormatInt(seq, 10) {
		return nil
	}
	out := &v1.GetTreeHashResponse{}
	if proto.Unmarshal([]byte(raw), out) != nil {
		return nil
	}
	return out
}

func (s *Service) store(ctx context.Context, ns string, seq int64, folders map[string]*v1.GetTreeHashResponse) {
	c, err := s.vk.Client()
	if err != nil {
		return
	}
	key := realtime.MerkleKey(ns)
	h := c.B().Hset().Key(key).FieldValue().FieldValue(seqField, strconv.FormatInt(seq, 10))
	for f, r := range folders {
		b, err := proto.Marshal(r)
		if err != nil {
			return
		}
		h = h.FieldValue(f, string(b))
	}
	for _, r := range c.DoMulti(ctx,
		c.B().Multi().Build(),
		c.B().Del().Key(key).Build(),
		h.Build(),
		c.B().Expire().Key(key).Seconds(int64(cacheTTL/time.Second)).Build(),
		c.B().Exec().Build()) {
		if err := r.Error(); err != nil {
			s.log.WarnContext(ctx, "merkle cache write failed", "err", err)
			return
		}
	}
}

// computeTree hashes every live folder of the namespace from one consistent snapshot and returns the seq it
// reflects with each folder's response, keyed like the cache fields.
func (s *Service) computeTree(ctx context.Context, ns pgtype.UUID) (int64, map[string]*v1.GetTreeHashResponse, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	seq, err := q.CurrentSeq(ctx, ns)
	if err != nil {
		return 0, nil, err
	}
	rows, err := q.LiveTree(ctx, ns)
	if err != nil {
		return 0, nil, err
	}
	kids := map[pgtype.UUID][]db.LiveTreeRow{} // the zero UUID is the root
	for _, r := range rows {
		kids[r.ParentID] = append(kids[r.ParentID], r)
	}
	folders := map[string]*v1.GetTreeHashResponse{}
	var walk func(parent pgtype.UUID, depth int) (hashing.Hash, error)
	walk = func(parent pgtype.UUID, depth int) (hashing.Hash, error) {
		if depth > 10000 {
			return hashing.Hash{}, fmt.Errorf("folder tree deeper than %d", depth)
		}
		out := &v1.GetTreeHashResponse{}
		entries := make([]merkle.Entry, 0, len(kids[parent]))
		for _, r := range kids[parent] {
			var h hashing.Hash
			var err error
			if r.IsDir {
				h, err = walk(r.ID, depth+1)
			} else {
				h, err = hashing.Parse(r.ContentHash)
			}
			if err != nil {
				return hashing.Hash{}, err
			}
			entries = append(entries, merkle.Entry{Name: r.Name, IsDir: r.IsDir, Hash: h})
			out.Children = append(out.Children, &v1.TreeEntry{Id: r.ID.String(), Name: r.Name, IsDir: r.IsDir, Hash: h.String()})
		}
		h := merkle.FolderHash(entries)
		out.Hash = h.String()
		slices.SortFunc(out.Children, func(a, b *v1.TreeEntry) int { return strings.Compare(a.Name, b.Name) })
		field := rootField
		if parent.Valid {
			field = parent.String()
		}
		folders[field] = out
		return h, nil
	}
	if _, err := walk(pgtype.UUID{}, 0); err != nil {
		return 0, nil, err
	}
	return seq, folders, nil
}
