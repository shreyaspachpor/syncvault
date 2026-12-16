package files

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/namespaces"
	"github.com/shreyaspachpor/syncvault/server/internal/quota"
	"github.com/shreyaspachpor/syncvault/server/internal/storage"
)

// LockTrees takes the tree locks of several namespaces in one global order, so transactions that lock
// overlapping sets cannot deadlock.
func LockTrees(ctx context.Context, q *db.Queries, nss ...pgtype.UUID) error {
	slices.SortFunc(nss, func(a, b pgtype.UUID) int { return strings.Compare(a.String(), b.String()) })
	for _, ns := range slices.Compact(nss) {
		if err := q.LockNamespaceTree(ctx, ns); err != nil {
			return err
		}
	}
	return nil
}

// Destination resolves a Move target: an empty id means the top of namespace ns (default: a's), a mount means
// the top of its shared namespace, anything else must be a folder the caller can see. It returns the caller's
// access there.
func Destination(ctx context.Context, q *db.Queries, user pgtype.UUID, a namespaces.Access, id, ns string) (namespaces.Access, pgtype.UUID, error) {
	if id == "" {
		if ns == "" || ns == a.NamespaceID.String() {
			return a, pgtype.UUID{}, nil
		}
		na, err := namespaces.Resolve(ctx, q, user, ns)
		return na, pgtype.UUID{}, err
	}
	f, fa, err := Load(ctx, q, user, id)
	if err != nil {
		return fa, pgtype.UUID{}, err
	}
	if f.MountNamespaceID.Valid {
		ma, err := namespaces.Of(ctx, q, user, f.MountNamespaceID)
		return ma, pgtype.UUID{}, err
	}
	if !f.IsDir {
		return fa, pgtype.UUID{}, invalid("the parent is not a folder")
	}
	return fa, f.ID, nil
}

// moveAcross moves a live item and its live subtree into another namespace (spec "Renames and moves"): chunk
// objects the target lacks are copied server-side, the items are created there with their current version
// (new ids, version 1), and the source goes to its namespace's trash, where its history stays. The target's
// owner is charged for the new chunks and the move fails with QUOTA_EXCEEDED when that goes over their quota.
func (s *Service) moveAcross(ctx context.Context, id auth.Identity, f db.FileInfo, src, dst namespaces.Access, parent pgtype.UUID, name string) (db.FileInfo, error) {
	var out db.FileInfo
	if err := dst.RequireWrite(); err != nil {
		return out, err
	}
	for _, ns := range []pgtype.UUID{src.NamespaceID, dst.NamespaceID} {
		if enc, err := s.q.IsNamespaceEncrypted(ctx, ns); err != nil {
			return out, err
		} else if enc {
			return out, precondition("files cannot be moved into or out of a vault: the server cannot re-encrypt them; copy them through a synced folder instead")
		}
	}
	items, err := s.q.LiveSubtree(ctx, f.ID)
	if err != nil {
		return out, err
	}
	copied := map[string]bool{}
	if err := s.copyMissing(ctx, s.q, items, dst.NamespaceID, copied); err != nil {
		return out, err
	}
	var srcSeq, dstSeq int64
	err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
		if err := LockTrees(ctx, q, src.NamespaceID, dst.NamespaceID); err != nil {
			return err
		}
		if err := lockLiveParent(ctx, q, dst.NamespaceID, parent); err != nil {
			return err
		}
		cur, err := q.GetFileInfo(ctx, f.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return namespaces.NotFound()
		}
		if err != nil {
			return err
		}
		if cur.NamespaceID != src.NamespaceID {
			return precondition("the item moved while it was being moved; try again")
		}
		// Re-read under the locks: edits committed since the copy above are moved too.
		if items, err = q.LiveSubtree(ctx, f.ID); err != nil {
			return err
		}
		if err := s.copyMissing(ctx, q, items, dst.NamespaceID, copied); err != nil {
			return err
		}
		newIDs := map[pgtype.UUID]pgtype.UUID{}
		var created []pgtype.UUID
		for i, it := range items {
			if it.IsMount {
				return precondition("the folder contains a shared folder; move that out first")
			}
			p := db.InsertFileParams{NamespaceID: dst.NamespaceID, ParentID: newIDs[it.ParentID], Name: it.Name, IsDir: it.IsDir}
			if i == 0 {
				p.ParentID, p.Name = parent, name
			}
			nid, err := q.InsertFile(ctx, p)
			if errors.Is(err, pgx.ErrNoRows) {
				return NameTaken()
			}
			if err != nil {
				return err
			}
			newIDs[it.ID], created = nid, append(created, nid)
			if !it.IsDir && it.CurrentVersion > 0 {
				if err := copyCurrentVersion(ctx, q, id, it.ID, nid, it.CurrentVersion); err != nil {
					return err
				}
			}
		}
		if err := s.addRefs(ctx, q, items, dst.NamespaceID); err != nil {
			return err
		}
		ids, err := q.SoftDeleteSubtree(ctx, f.ID)
		if err != nil {
			return err
		}
		if srcSeq, err = Changes(ctx, q, src.NamespaceID, ids, "delete", 0, id.DeviceID); err != nil {
			return err
		}
		if dstSeq, err = Changes(ctx, q, dst.NamespaceID, created, "create", 0, id.DeviceID); err != nil {
			return err
		}
		out, err = q.GetFileInfo(ctx, created[0])
		return err
	})
	if err != nil {
		return out, err
	}
	Publish(ctx, s.log, s.vk, src.NamespaceID, srcSeq)
	Publish(ctx, s.log, s.vk, dst.NamespaceID, dstSeq)
	return out, nil
}

func fileIDs(items []db.LiveSubtreeRow) []pgtype.UUID {
	var ids []pgtype.UUID
	for _, it := range items {
		if !it.IsDir {
			ids = append(ids, it.ID)
		}
	}
	return ids
}

// copyMissing copies the items' current chunks that the target namespace has no row for and that were not
// copied yet. A chunk copied but then not recorded (a failed move) is an orphan for CP9's cleanup.
func (s *Service) copyMissing(ctx context.Context, q *db.Queries, items []db.LiveSubtreeRow, dst pgtype.UUID, copied map[string]bool) error {
	chunks, err := q.CurrentChunksOf(ctx, fileIDs(items))
	if err != nil || len(chunks) == 0 {
		return err
	}
	hashes := make([]string, len(chunks))
	for i, c := range chunks {
		hashes[i] = c.Hash
	}
	have, err := q.ExistingChunks(ctx, db.ExistingChunksParams{NamespaceID: dst, Hashes: hashes})
	if err != nil {
		return err
	}
	for _, h := range have {
		copied[h] = true
	}
	var from, to []string
	for _, c := range chunks {
		if !copied[c.Hash] {
			from, to = append(from, c.StorageKey), append(to, storage.Key(dst.String(), c.Hash))
		}
	}
	if err := storage.CopyAll(ctx, s.blob, from, to); err != nil {
		return err
	}
	for _, c := range chunks {
		copied[c.Hash] = true
	}
	return nil
}

// addRefs adds the moved versions' chunk references to the target namespace and charges its owner.
func (s *Service) addRefs(ctx context.Context, q *db.Queries, items []db.LiveSubtreeRow, dst pgtype.UUID) error {
	chunks, err := q.CurrentChunksOf(ctx, fileIDs(items))
	if err != nil || len(chunks) == 0 {
		return err
	}
	p := db.AddChunkRefsParams{NamespaceID: dst}
	for _, c := range chunks {
		p.Hashes = append(p.Hashes, c.Hash)
		p.Sizes = append(p.Sizes, c.Size)
		p.StoredSizes = append(p.StoredSizes, c.StoredSize)
		p.Encodings = append(p.Encodings, c.Encoding)
		p.Refs = append(p.Refs, c.N)
	}
	newBytes, err := q.AddChunkRefs(ctx, p)
	if err != nil {
		return err
	}
	return quota.Charge(ctx, q, dst, newBytes)
}

// copyCurrentVersion gives the moved copy a version 1 with the source's current chunk list; no bytes move.
func copyCurrentVersion(ctx context.Context, q *db.Queries, id auth.Identity, from, to pgtype.UUID, version int64) error {
	v, err := q.GetVersion(ctx, db.GetVersionParams{FileID: from, VersionNo: version})
	if err != nil {
		return err
	}
	vid, err := q.InsertVersion(ctx, db.InsertVersionParams{
		FileID: to, VersionNo: 1, Size: v.Size, ContentHash: v.ContentHash,
		CreatedByUser: id.UserID, CreatedByDevice: id.DeviceID, Origin: "upload",
	})
	if err != nil {
		return err
	}
	if err := q.CopyVersionChunks(ctx, db.CopyVersionChunksParams{NewVersionID: vid, OldVersionID: v.ID}); err != nil {
		return err
	}
	return q.SetCurrentVersion(ctx, db.SetCurrentVersionParams{ID: to, VersionNo: 1, Size: v.Size})
}
