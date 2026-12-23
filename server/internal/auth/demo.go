package auth

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
)

// demoReads is everything a demo session may call (default deny, so a new procedure is closed until listed).
var demoReads = map[string]bool{
	syncvaultv1connect.AccountServiceGetUsageProcedure:       true,
	syncvaultv1connect.DeviceServiceListDevicesProcedure:     true,
	syncvaultv1connect.FileServiceListFolderProcedure:        true,
	syncvaultv1connect.FileServiceStatProcedure:              true,
	syncvaultv1connect.FileServiceGetDownloadPlanProcedure:   true,
	syncvaultv1connect.FileServiceListTrashProcedure:         true,
	syncvaultv1connect.FileServiceListVersionsProcedure:      true,
	syncvaultv1connect.KeyServiceGetMyKeysProcedure:          true,
	syncvaultv1connect.ShareServiceListMembersProcedure:      true,
	syncvaultv1connect.ShareServiceListSharedWithMeProcedure: true,
	syncvaultv1connect.SyncServiceListChangesProcedure:       true,
	syncvaultv1connect.SyncServiceWatchChangesProcedure:      true,
}

// demoStartsPerMinute limits StartDemo per visitor IP; a session lasts accessTTL.
const demoStartsPerMinute = 10

const demoDeviceName = "Demo visitors"

// StartDemo implements AuthService.StartDemo. All visitors share one device, so visits add no rows.
func (s *Service) StartDemo(ctx context.Context, req *connect.Request[v1.StartDemoRequest]) (*connect.Response[v1.StartDemoResponse], error) {
	noDemo := connect.NewError(connect.CodeNotFound, errors.New("this server has no demo"))
	if s.DemoEmail == "" {
		return nil, noDemo
	}
	if !req.Msg.GetCheckOnly() {
		ok, err := Allow(ctx, s.vk, "rl:ip:"+s.clientIP(ctx, req.Peer(), req.Header())+":demo", demoStartsPerMinute)
		if err != nil {
			return nil, Internal(ctx, s.log, err)
		}
		if !ok {
			return nil, RateLimited("too many demo visits, try again in a minute")
		}
	}
	u, err := s.q.GetUserByEmail(ctx, s.DemoEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, noDemo
	}
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	if req.Msg.GetCheckOnly() {
		return connect.NewResponse(&v1.StartDemoResponse{}), nil
	}
	dev, err := s.demoDevice(ctx, u.ID)
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	access, exp, err := s.tokens.access(u.ID.String(), dev.String(), true)
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.StartDemoResponse{Session: &v1.Session{
		AccessToken: access, AccessExpiresAt: timestamppb.New(exp), UserId: u.ID.String(), DeviceId: dev.String(),
	}}), nil
}

// demoDevice finds or creates the shared device. Two first visitors at once may each create one, which is harmless.
func (s *Service) demoDevice(ctx context.Context, userID pgtype.UUID) (pgtype.UUID, error) {
	devs, err := s.q.ListDevices(ctx, userID)
	if err != nil {
		return pgtype.UUID{}, err
	}
	for _, d := range devs {
		if d.Name == demoDeviceName {
			return d.ID, nil
		}
	}
	d, err := s.q.CreateDevice(ctx, db.CreateDeviceParams{UserID: userID, Name: demoDeviceName, Platform: "web"})
	return d.ID, err
}
