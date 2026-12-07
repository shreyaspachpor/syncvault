// Package devices implements DeviceService: the caller's devices and their revocation.
package devices

import (
	"context"
	"errors"
	"log/slog"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
)

// Service implements syncvaultv1connect.DeviceServiceHandler. Every RPC requires authentication.
type Service struct {
	pool   *pgxpool.Pool
	q      *db.Queries
	tokens *auth.Tokens
	vk     *realtime.Valkey
	log    *slog.Logger
}

// NewService returns the DeviceService handler.
func NewService(pool *pgxpool.Pool, tokens *auth.Tokens, vk *realtime.Valkey, log *slog.Logger) *Service {
	return &Service{pool: pool, q: db.New(pool), tokens: tokens, vk: vk, log: log}
}

func notFound() error { return connect.NewError(connect.CodeNotFound, errors.New("device not found")) }

func toProto(d db.Device, current pgtype.UUID) *v1.Device {
	return &v1.Device{Id: d.ID.String(), Name: d.Name, Platform: d.Platform, ClientVersion: d.ClientVersion,
		LastSeenAt: timestamppb.New(d.LastSeenAt.Time), CreatedAt: timestamppb.New(d.CreatedAt.Time), Current: d.ID == current}
}

// RegisterDevice implements DeviceService.RegisterDevice: a new device and a session bound to it.
func (s *Service) RegisterDevice(ctx context.Context, req *connect.Request[v1.RegisterDeviceRequest]) (*connect.Response[v1.RegisterDeviceResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	dev, err := auth.ValidateDevice(req.Msg.GetDevice())
	if err != nil {
		return nil, err
	}
	var sess *v1.Session
	var d db.Device
	err = db.InTx(ctx, s.pool, func(q *db.Queries) (err error) {
		sess, d, err = s.tokens.Issue(ctx, q, id.UserID, dev, false)
		return err
	})
	if err != nil {
		return nil, auth.Internal(ctx, s.log, err)
	}
	res := connect.NewResponse(&v1.RegisterDeviceResponse{Device: toProto(d, id.DeviceID), Session: sess})
	auth.Deliver(res.Header(), sess, d.Platform)
	return res, nil
}

// ListDevices implements DeviceService.ListDevices.
func (s *Service) ListDevices(ctx context.Context, _ *connect.Request[v1.ListDevicesRequest]) (*connect.Response[v1.ListDevicesResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.q.ListDevices(ctx, id.UserID)
	if err != nil {
		return nil, auth.Internal(ctx, s.log, err)
	}
	out := make([]*v1.Device, len(rows))
	for i, d := range rows {
		out[i] = toProto(d, id.DeviceID)
	}
	return connect.NewResponse(&v1.ListDevicesResponse{Devices: out}), nil
}

// RenameDevice implements DeviceService.RenameDevice.
func (s *Service) RenameDevice(ctx context.Context, req *connect.Request[v1.RenameDeviceRequest]) (*connect.Response[v1.RenameDeviceResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	name, err := auth.CleanName(req.Msg.GetName(), "name")
	if err != nil {
		return nil, err
	}
	var did pgtype.UUID
	if did.Scan(req.Msg.GetDeviceId()) != nil {
		return nil, notFound()
	}
	d, err := s.q.RenameDevice(ctx, db.RenameDeviceParams{ID: did, UserID: id.UserID, Name: name})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound()
	}
	if err != nil {
		return nil, auth.Internal(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.RenameDeviceResponse{Device: toProto(d, id.DeviceID)}), nil
}

var errNoDevice = errors.New("no such device")

// RevokeDevice implements DeviceService.RevokeDevice: the device and all its refresh tokens, in one transaction.
func (s *Service) RevokeDevice(ctx context.Context, req *connect.Request[v1.RevokeDeviceRequest]) (*connect.Response[v1.RevokeDeviceResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	var did pgtype.UUID
	if did.Scan(req.Msg.GetDeviceId()) != nil {
		return nil, notFound()
	}
	err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
		n, err := q.RevokeDevice(ctx, db.RevokeDeviceParams{ID: did, UserID: id.UserID})
		if err != nil {
			return err
		}
		if n == 0 {
			return errNoDevice
		}
		return q.RevokeDeviceTokens(ctx, did)
	})
	if errors.Is(err, errNoDevice) {
		return nil, notFound()
	}
	if err != nil {
		return nil, auth.Internal(ctx, s.log, err)
	}
	// Close the device's open change streams on every instance. Requests are already refused (each re-checks the
	// device); if this publish fails a stream stays open until its next heartbeat's device check.
	if err := s.vk.PublishRevoked(ctx, did.String()); err != nil {
		s.log.WarnContext(ctx, "publish revocation failed", "err", err)
	}
	return connect.NewResponse(&v1.RevokeDeviceResponse{}), nil
}
