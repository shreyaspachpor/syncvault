// Package changes implements SyncService: the per-namespace change log with device cursors, the push stream
// that says "namespace changed", and Merkle folder hashes for anti-entropy.
package changes

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/namespaces"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
)

// MaxChanges is ListChanges' default and maximum page size.
const MaxChanges = 1000

// Service implements syncvaultv1connect.SyncServiceHandler. Every RPC requires authentication.
type Service struct {
	pool *pgxpool.Pool
	q    *db.Queries
	vk   *realtime.Valkey
	hub  *realtime.Hub
	log  *slog.Logger
	// Heartbeat is the keep-alive interval of WatchChanges (spec: 25 s); tests shorten it.
	Heartbeat time.Duration
}

// NewService returns the SyncService handler.
func NewService(pool *pgxpool.Pool, vk *realtime.Valkey, hub *realtime.Hub, log *slog.Logger) *Service {
	return &Service{pool: pool, q: db.New(pool), vk: vk, hub: hub, log: log, Heartbeat: 25 * time.Second}
}

// ListChanges implements SyncService.ListChanges.
func (s *Service) ListChanges(ctx context.Context, req *connect.Request[v1.ListChangesRequest]) (*connect.Response[v1.ListChangesResponse], error) {
	out, err := s.listChanges(ctx, req.Msg)
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(out), nil
}

func (s *Service) listChanges(ctx context.Context, m *v1.ListChangesRequest) (*v1.ListChangesResponse, error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := namespaces.Resolve(ctx, s.q, id.UserID, m.GetNamespaceId())
	if err != nil {
		return nil, err
	}
	since, limit := m.GetSinceSeq(), m.GetLimit()
	if since < 0 || limit < 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("since_seq and limit must not be negative"))
	}
	if limit == 0 || limit > MaxChanges {
		limit = MaxChanges
	}
	rows, err := s.q.ListChanges(ctx, db.ListChangesParams{NamespaceID: a.NamespaceID, SinceSeq: since, RowLimit: limit + 1})
	if err != nil {
		return nil, err
	}
	// The floor is read after the rows: compaction deletes rows and raises the floor in one transaction, so a
	// page read before a compaction is complete, and one read after it is caught here.
	floor, err := s.q.ChangeLogFloor(ctx, a.NamespaceID)
	if err != nil {
		return nil, err
	}
	if since < floor {
		return nil, files.ReasonError(connect.CodeOutOfRange, v1.ErrorReason_ERROR_REASON_CURSOR_EXPIRED,
			"the change log no longer reaches back to since_seq; resync with GetTreeHash")
	}
	out := &v1.ListChangesResponse{LastSeq: since}
	if len(rows) > int(limit) {
		rows, out.HasMore = rows[:limit], true
	}
	ids := make([]pgtype.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.FileID
	}
	infos, err := s.q.FileInfosByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[pgtype.UUID]db.FileInfo, len(infos))
	for _, f := range infos {
		byID[f.ID] = f
	}
	ns := a.NamespaceID.String()
	for _, r := range rows {
		c := &v1.Change{Seq: r.Seq, NamespaceId: ns, FileId: r.FileID.String(), Action: r.Action,
			VersionNo: r.VersionNo, At: timestamppb.New(r.At.Time), Deleted: true}
		if r.ActorDeviceID.Valid {
			c.ActorDeviceId = r.ActorDeviceID.String()
		}
		if f, ok := byID[r.FileID]; ok { // purged files have no current state
			c.File, c.Deleted = files.ToProto(f), f.DeletedAt.Valid
		}
		out.Changes = append(out.Changes, c)
		out.LastSeq = r.Seq
	}
	err = s.q.UpsertDeviceCursor(ctx, db.UpsertDeviceCursorParams{DeviceID: id.DeviceID, NamespaceID: a.NamespaceID, LastSeq: out.LastSeq})
	return out, err
}

// WatchChanges implements SyncService.WatchChanges. It first sends each watched namespace's current seq (which
// also tells the client the stream is live), then an event per new seq, and a heartbeat every s.Heartbeat.
// Events coalesce: a slow client gets the latest seq per namespace, never a backlog.
func (s *Service) WatchChanges(ctx context.Context, req *connect.Request[v1.WatchChangesRequest], stream *connect.ServerStream[v1.WatchChangesResponse]) error {
	err := s.watch(ctx, req.Msg, stream)
	if err == nil || clientGone(ctx, err) {
		return nil
	}
	return files.Fail(ctx, s.log, err)
}

// clientGone reports an error caused by the client closing the stream (tab closed, reconnect): a normal end.
func clientGone(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || connect.CodeOf(err) == connect.CodeCanceled
}

func (s *Service) watch(ctx context.Context, m *v1.WatchChangesRequest, stream *connect.ServerStream[v1.WatchChangesResponse]) error {
	id, err := auth.Caller(ctx)
	if err != nil {
		return err
	}
	var explicit []pgtype.UUID // nil: every namespace the user belongs to, now and as that changes
	for _, raw := range m.GetNamespaceIds() {
		a, err := namespaces.Resolve(ctx, s.q, id.UserID, raw)
		if err != nil {
			return err
		}
		explicit = append(explicit, a.NamespaceID)
	}
	device := id.DeviceID.String()
	// Subscribed before memberships are read, so a membership change in between is still signalled.
	sub, done, err := s.hub.Subscribe(ctx, device, id.UserID.String(), nil)
	if err != nil {
		return err
	}
	defer done()
	s.touch(ctx, device)
	watched := map[pgtype.UUID]bool{}
	// rewatch re-reads what the stream may watch and sends the current seq of each newly watched namespace
	// (after updating the hub, so nothing between that read and the next event is lost).
	rewatch := func() error {
		nss, err := s.q.MemberNamespaces(ctx, id.UserID)
		if err != nil {
			return err
		}
		if explicit != nil {
			nss = slices.DeleteFunc(nss, func(ns pgtype.UUID) bool { return !slices.Contains(explicit, ns) })
		}
		names := make([]string, len(nss))
		for i, ns := range nss {
			names[i] = ns.String()
		}
		s.hub.Watch(sub, names)
		now := map[pgtype.UUID]bool{}
		for i, ns := range nss {
			now[ns] = true
			if watched[ns] {
				continue
			}
			seq, err := s.q.CurrentSeq(ctx, ns)
			if err != nil {
				return err
			}
			if err := stream.Send(&v1.WatchChangesResponse{NamespaceId: names[i], Seq: seq}); err != nil {
				return err
			}
		}
		watched = now
		return nil
	}
	if err := rewatch(); err != nil {
		return err
	}
	tick := time.NewTicker(s.Heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-sub.Revoked():
			return connect.NewError(connect.CodeUnauthenticated, errors.New("device revoked"))
		case <-sub.Memberships():
			if err := rewatch(); err != nil {
				return err
			}
		case <-sub.Notify():
			for ns, seq := range sub.Take() {
				if err := stream.Send(&v1.WatchChangesResponse{NamespaceId: ns, Seq: seq}); err != nil {
					return err
				}
			}
		case <-tick.C:
			// Backstop for a revocation event lost while Valkey was unreachable.
			active, err := s.q.CheckDevice(ctx, db.CheckDeviceParams{ID: id.DeviceID, UserID: id.UserID})
			if err != nil {
				return err
			}
			if !active {
				return connect.NewError(connect.CodeUnauthenticated, errors.New("device revoked"))
			}
			s.touch(ctx, device)
			if err := stream.Send(&v1.WatchChangesResponse{Heartbeat: true}); err != nil {
				return err
			}
		}
	}
}

func (s *Service) touch(ctx context.Context, device string) {
	if err := s.vk.TouchPresence(ctx, device); err != nil && !clientGone(ctx, err) {
		s.log.WarnContext(ctx, "presence update failed", "err", err)
	}
}
