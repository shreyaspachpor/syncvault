package uploads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shreyaspachpor/syncvault/pkg/names"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/shreyaspachpor/syncvault/pkg/chunker"
	"github.com/shreyaspachpor/syncvault/pkg/compress"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/metrics"
	"github.com/shreyaspachpor/syncvault/server/internal/namespaces"
	"github.com/shreyaspachpor/syncvault/server/internal/quota"
)

// maxConflictTries bounds the counter added to a conflicted copy's name when that name is taken too.
const maxConflictTries = 20

// CommitUpload implements UploadService.CommitUpload (spec steps 4–5). Committing the same session twice
// returns the first result.
func (s *Service) CommitUpload(ctx context.Context, req *connect.Request[v1.CommitUploadRequest]) (*connect.Response[v1.CommitUploadResponse], error) {
	res, err := s.commit(ctx, req.Msg.GetSessionId())
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

func replay(sess db.UploadSession) (*v1.CommitUploadResponse, error) {
	out := &v1.CommitUploadResponse{}
	return out, protojson.Unmarshal(sess.Result, out)
}

func (s *Service) commit(ctx context.Context, sid string) (*v1.CommitUploadResponse, error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	sess, err := s.session(ctx, s.q, id.UserID, sid, false)
	if err != nil {
		return nil, err
	}
	switch {
	case sess.Status == "committed":
		return replay(sess)
	case sess.Status == "aborted":
		return nil, precondition("upload session was aborted")
	case s.now().After(sess.ExpiresAt.Time):
		return nil, precondition("upload session expired; start a new upload")
	}
	a, err := namespaces.Of(ctx, s.q, id.UserID, sess.NamespaceID)
	if err != nil {
		return nil, err
	}
	if err := a.RequireWrite(); err != nil {
		return nil, err
	}
	var refs []chunkRef
	if err := json.Unmarshal(sess.ChunkList, &refs); err != nil {
		return nil, err
	}

	// Confirm every chunk exists before the transaction: recorded in the namespace, or uploaded just now.
	uniq := distinct(refs)
	fresh, err := s.notStored(ctx, s.q, sess.NamespaceID, uniq)
	if err != nil {
		return nil, err
	}
	objs, err := s.heads(ctx, sess.NamespaceID.String(), fresh)
	if err != nil {
		return nil, err
	}
	stored := map[string]chunkRef{} // what to record for chunks new to the namespace: the object as it is now
	for _, r := range fresh {
		o, ok := objs[r.Hash]
		if !ok {
			return nil, precondition(fmt.Sprintf("%d chunk(s) have not been uploaded yet; call GetUploadSession", len(fresh)-len(objs)))
		}
		if o.Encoding != compress.Raw && o.Encoding != compress.Zstd {
			return nil, precondition("a stored chunk has an unknown encoding; upload it again")
		}
		// Another session may have stored the same chunk with a different encoding; the object is what counts.
		r.Encoding, r.StoredSize = o.Encoding, o.Size
		stored[r.Hash] = r
	}
	device, err := s.q.GetDeviceName(ctx, sess.DeviceID)
	if err != nil {
		return nil, err
	}

	var out *v1.CommitUploadResponse
	var seq, uploaded int64
	var conflict bool
	err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
		// Serialises with Delete and Move, so a new file never lands in a folder being deleted.
		if err := q.LockNamespaceTree(ctx, sess.NamespaceID); err != nil {
			return err
		}
		locked, err := s.session(ctx, q, id.UserID, sid, true)
		if err != nil {
			return err
		}
		if locked.Status == "committed" { // a concurrent commit of the same session won
			out, err = replay(locked)
			return err
		}
		if locked.Status != "open" {
			return precondition("upload session was aborted")
		}
		if sess.KeyEpoch > 0 { // a vault: FOR SHARE makes a concurrent rotation wait for this commit
			cur, err := q.LockNamespaceEpoch(ctx, sess.NamespaceID)
			switch {
			case err != nil:
				return err
			case cur.RotationRequired: // a member left after this session began
				return rotationRequired()
			case cur.KeyEpoch != sess.KeyEpoch:
				return staleEpoch()
			}
		}
		fileID, version, origin, revived, err := s.target(ctx, q, sess, device)
		if err != nil {
			return err
		}
		if len(revived) > 0 {
			if _, err := files.Changes(ctx, q, sess.NamespaceID, revived, "restore", 0, sess.DeviceID); err != nil {
				return err
			}
		}
		if uploaded, err = s.writeVersion(ctx, q, sess, id, fileID, version, origin, refs, uniq, stored); err != nil {
			return err
		}
		conflict = origin == "conflict"
		action := "update"
		if version == 1 { // a new file or a conflicted copy
			action = "create"
		}
		if seq, err = files.Changes(ctx, q, sess.NamespaceID, []pgtype.UUID{fileID}, action, version, sess.DeviceID); err != nil {
			return err
		}
		f, err := q.GetFileInfo(ctx, fileID)
		if err != nil {
			return err
		}
		out = &v1.CommitUploadResponse{File: files.ToProto(f), VersionNo: version, ConflictedCopy: origin == "conflict"}
		result, err := protojson.Marshal(out)
		if err != nil {
			return err
		}
		return q.FinishUploadSession(ctx, db.FinishUploadSessionParams{ID: sess.ID, Status: "committed", Result: result})
	})
	if err == nil {
		metrics.BytesUploaded.Add(float64(uploaded))
		if conflict {
			metrics.CommitConflicts.Inc()
		}
		files.Publish(ctx, s.log, s.vk, sess.NamespaceID, seq)
	}
	return out, err
}

// target picks the file and version number the commit writes: the next version of the edited file, a new
// file, or a conflicted copy next to it when the edit is stale or the new file's name is taken. An edit to a
// deleted file, or a new file in a deleted folder, first revives what was deleted (edits win over deletes);
// revived lists those items for the change log.
func (s *Service) target(ctx context.Context, q *db.Queries, sess db.UploadSession, device string) (pgtype.UUID, int64, string, []pgtype.UUID, error) {
	var none pgtype.UUID
	gone := func(err error, what string) error {
		if errors.Is(err, pgx.ErrNoRows) {
			return precondition(what + " was permanently deleted")
		}
		return err
	}
	if sess.FileID.Valid {
		f, err := q.LockFile(ctx, sess.FileID)
		if err != nil {
			return none, 0, "", nil, gone(err, "the file")
		}
		if f.NamespaceID != sess.NamespaceID {
			return none, 0, "", nil, precondition("the file moved into a shared folder; start the upload again")
		}
		var revived []pgtype.UUID
		if f.DeletedAt.Valid {
			if revived, err = files.Revive(ctx, q, sess.NamespaceID, f.ID); err != nil {
				return none, 0, "", nil, gone(err, "a folder above the file")
			}
			if f, err = q.LockFile(ctx, sess.FileID); err != nil { // re-read: Revive may have renamed it
				return none, 0, "", nil, err
			}
		}
		if f.CurrentVersion == sess.BaseVersion {
			return f.ID, f.CurrentVersion + 1, "upload", revived, nil
		}
		id, err := s.conflictedCopy(ctx, q, sess.NamespaceID, f.ParentID, f.Name, device)
		return id, 1, "conflict", revived, err
	}
	if sess.ParentID.Valid {
		p, err := q.LockFile(ctx, sess.ParentID) // a trashed parent is revived below
		if err != nil {
			return none, 0, "", nil, gone(err, "the destination folder")
		}
		if p.NamespaceID != sess.NamespaceID {
			return none, 0, "", nil, precondition("the destination folder moved into a shared folder; start the upload again")
		}
	}
	revived, err := files.Revive(ctx, q, sess.NamespaceID, sess.ParentID)
	if err != nil {
		return none, 0, "", nil, gone(err, "the destination folder")
	}
	id, err := q.InsertFile(ctx, db.InsertFileParams{NamespaceID: sess.NamespaceID, ParentID: sess.ParentID, Name: sess.Name})
	if err == nil {
		return id, 1, "upload", revived, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return none, 0, "", nil, err
	}
	id, err = s.conflictedCopy(ctx, q, sess.NamespaceID, sess.ParentID, sess.Name, device)
	return id, 1, "conflict", revived, err
}

// conflictedCopy creates a new file named after name as a conflicted copy from device.
func (s *Service) conflictedCopy(ctx context.Context, q *db.Queries, ns, parent pgtype.UUID, name, device string) (pgtype.UUID, error) {
	at := s.now()
	for n := 1; n <= maxConflictTries; n++ {
		id, err := q.InsertFile(ctx, db.InsertFileParams{NamespaceID: ns, ParentID: parent, Name: names.Conflict(name, device, at, n)})
		if !errors.Is(err, pgx.ErrNoRows) {
			return id, err
		}
	}
	return pgtype.UUID{}, files.NameTaken()
}

// writeVersion records the version, its chunk list, the chunk references and the owner's used bytes.
func (s *Service) writeVersion(ctx context.Context, q *db.Queries, sess db.UploadSession, id auth.Identity, fileID pgtype.UUID,
	version int64, origin string, refs, uniq []chunkRef, stored map[string]chunkRef) (int64, error) {
	chunks := make([]chunker.Chunk, len(refs))
	p := db.InsertVersionChunksParams{Idxs: make([]int32, len(refs)), Hashes: make([]string, len(refs)),
		Offsets: make([]int64, len(refs)), Lengths: make([]int64, len(refs))}
	counts := map[string]int64{}
	var off int64
	for i, r := range refs {
		h, err := hashing.Parse(r.Hash)
		if err != nil {
			return 0, err
		}
		chunks[i] = chunker.Chunk{Offset: off, Length: int(r.Size), Hash: h}
		p.Idxs[i], p.Hashes[i], p.Offsets[i], p.Lengths[i] = int32(i), r.Hash, off, r.Size //nolint:gosec // i < 2^31: at most 50 GiB / 1 byte chunks is bounded by the request size limit
		counts[r.Hash]++
		off += r.Size
	}
	vid, err := q.InsertVersion(ctx, db.InsertVersionParams{
		FileID: fileID, VersionNo: version, Size: sess.Size, ContentHash: chunker.ContentHash(chunks).String(),
		CreatedByUser: id.UserID, CreatedByDevice: sess.DeviceID, Origin: origin,
	})
	if err != nil {
		return 0, err
	}
	p.VersionID = vid
	if err := q.InsertVersionChunks(ctx, p); err != nil {
		return 0, err
	}
	var recorded []string // chunks the pre-check found recorded: they must still be, now under lock
	for _, r := range uniq {
		if _, ok := stored[r.Hash]; !ok {
			recorded = append(recorded, r.Hash)
		}
	}
	if len(recorded) > 0 {
		n, err := q.LockRecordedChunks(ctx, db.LockRecordedChunksParams{NamespaceID: sess.NamespaceID, Hashes: recorded})
		if err != nil {
			return 0, err
		}
		if n != int64(len(recorded)) {
			return 0, connect.NewError(connect.CodeAborted,
				errors.New("a chunk was garbage-collected during the upload; call GetUploadSession and upload it again"))
		}
	}
	refsArg := db.AddChunkRefsParams{NamespaceID: sess.NamespaceID}
	for _, r := range uniq {
		if st, ok := stored[r.Hash]; ok {
			r = st
		}
		refsArg.Hashes = append(refsArg.Hashes, r.Hash)
		refsArg.Sizes = append(refsArg.Sizes, r.Size)
		refsArg.StoredSizes = append(refsArg.StoredSizes, r.StoredSize)
		refsArg.Encodings = append(refsArg.Encodings, r.Encoding)
		refsArg.Refs = append(refsArg.Refs, counts[r.Hash])
	}
	newBytes, err := q.AddChunkRefs(ctx, refsArg)
	if err != nil {
		return 0, err
	}
	// Over quota rolls back the whole transaction, so no version is written.
	if err := quota.Charge(ctx, q, sess.NamespaceID, newBytes); err != nil {
		return 0, err
	}
	return newBytes, q.SetCurrentVersion(ctx, db.SetCurrentVersionParams{ID: fileID, VersionNo: version, Size: sess.Size})
}
