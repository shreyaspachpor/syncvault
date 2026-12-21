package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"

	"connectrpc.com/connect"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/users"
)

// NewWebAuthn configures the relying party for the web app's origin: resident keys and user verification required.
func NewWebAuthn(origin string) (*webauthn.WebAuthn, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("WEB_ORIGIN must be an origin like https://syncvault.example.com")
	}
	return webauthn.New(&webauthn.Config{
		RPID:                  u.Hostname(),
		RPDisplayName:         "SyncVault",
		RPOrigins:             []string{origin},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
			UserVerification:   protocol.VerificationRequired,
		},
	})
}

// ceremony is what a webauthn_challenges row holds between Begin and Finish.
type ceremony struct {
	Purpose     string               `json:"purpose"` // signup, add or login
	Email       string               `json:"email,omitempty"`
	DisplayName string               `json:"display_name,omitempty"`
	UserID      pgtype.UUID          `json:"user_id"` // signup: pre-allocated users.id, also the WebAuthn user handle
	Data        webauthn.SessionData `json:"data"`
}

type waUser struct {
	id            pgtype.UUID
	name, display string
	creds         []webauthn.Credential
}

func (u waUser) WebAuthnID() []byte                         { return u.id.Bytes[:] }
func (u waUser) WebAuthnName() string                       { return u.name }
func (u waUser) WebAuthnDisplayName() string                { return u.display }
func (u waUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (s *Service) loadUser(ctx context.Context, id pgtype.UUID) (waUser, error) {
	u, err := s.q.GetUser(ctx, id)
	if err != nil {
		return waUser{}, err
	}
	pks, err := s.q.ListPasskeys(ctx, id)
	if err != nil {
		return waUser{}, err
	}
	wu := waUser{id: u.ID, name: u.Email, display: u.DisplayName}
	for _, p := range pks {
		tr := make([]protocol.AuthenticatorTransport, len(p.Transports))
		for i, t := range p.Transports {
			tr[i] = protocol.AuthenticatorTransport(t)
		}
		wu.creds = append(wu.creds, webauthn.Credential{
			ID: p.CredentialID, PublicKey: p.PublicKey, AttestationType: p.AttestationType, Transport: tr,
			// UV was required at registration, so it is initialised; UP is always set by a real ceremony.
			Flags:         webauthn.CredentialFlags{UserPresent: true, UserVerified: true, BackupEligible: p.BackupEligible, BackupState: p.BackupState},
			Authenticator: webauthn.Authenticator{AAGUID: p.Aaguid, SignCount: uint32(p.SignCount)}, //nolint:gosec // stored from a uint32
		})
	}
	return wu, nil
}

func (s *Service) saveChallenge(ctx context.Context, owner pgtype.UUID, c ceremony) (string, error) {
	if err := s.q.PurgeExpiredChallenges(ctx); err != nil {
		return "", err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	id, err := s.q.CreateChallenge(ctx, db.CreateChallengeParams{UserID: owner, Session: data})
	return id.String(), err
}

// takeChallenge consumes a ceremony; unknown, used and expired IDs all give NotFound.
func (s *Service) takeChallenge(ctx context.Context, id string) (ceremony, error) {
	var c ceremony
	var uid pgtype.UUID
	if uid.Scan(id) != nil {
		return c, connect.NewError(connect.CodeNotFound, errors.New("passkey challenge expired or unknown"))
	}
	row, err := s.q.TakeChallenge(ctx, uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, connect.NewError(connect.CodeNotFound, errors.New("passkey challenge expired or unknown"))
	}
	if err != nil {
		return c, Internal(ctx, s.log, err)
	}
	if err := json.Unmarshal(row.Session, &c); err != nil {
		return c, Internal(ctx, s.log, err)
	}
	return c, nil
}

// BeginPasskeyRegistration implements AuthService.BeginPasskeyRegistration.
func (s *Service) BeginPasskeyRegistration(ctx context.Context, req *connect.Request[v1.BeginPasskeyRegistrationRequest]) (*connect.Response[v1.BeginPasskeyRegistrationResponse], error) {
	var u waUser
	var c ceremony
	var owner pgtype.UUID
	if id, ok := IdentityFrom(ctx); ok {
		var err error
		if u, err = s.loadUser(ctx, id.UserID); err != nil {
			return nil, Internal(ctx, s.log, err)
		}
		c = ceremony{Purpose: "add", UserID: id.UserID}
		owner = id.UserID
	} else {
		email, err := normalizeEmail(req.Msg.GetEmail())
		if err != nil {
			return nil, err
		}
		name, err := CleanName(req.Msg.GetDisplayName(), "display_name")
		if err != nil {
			return nil, err
		}
		if full, err := users.Full(ctx, s.pool, s.MaxAccounts); err != nil {
			return nil, Internal(ctx, s.log, err)
		} else if full { // refuse before anyone creates a passkey for an account that cannot exist
			return nil, errAccountLimit()
		}
		taken, err := s.q.EmailTaken(ctx, email)
		if err != nil {
			return nil, Internal(ctx, s.log, err)
		}
		if taken {
			return nil, emailTaken()
		}
		nid, err := s.q.NewID(ctx)
		if err != nil {
			return nil, Internal(ctx, s.log, err)
		}
		u = waUser{id: nid, name: email, display: name}
		c = ceremony{Purpose: "signup", Email: email, DisplayName: name, UserID: nid}
	}
	creation, sd, err := s.wa.BeginRegistration(u, webauthn.WithExclusions(webauthn.Credentials(u.creds).CredentialDescriptors()))
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	c.Data = *sd
	chID, err := s.saveChallenge(ctx, owner, c)
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	opts, err := json.Marshal(creation.Response)
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.BeginPasskeyRegistrationResponse{ChallengeId: chID, OptionsJson: string(opts)}), nil
}

// FinishPasskeyRegistration implements AuthService.FinishPasskeyRegistration.
func (s *Service) FinishPasskeyRegistration(ctx context.Context, req *connect.Request[v1.FinishPasskeyRegistrationRequest]) (*connect.Response[v1.FinishPasskeyRegistrationResponse], error) {
	m := req.Msg
	pkName := "Passkey"
	if m.GetPasskeyName() != "" {
		var err error
		if pkName, err = CleanName(m.GetPasskeyName(), "passkey_name"); err != nil {
			return nil, err
		}
	}
	id, authed := IdentityFrom(ctx)
	var dev *v1.DeviceInfo
	if !authed { // validate before consuming the challenge
		var err error
		if dev, err = ValidateDevice(m.GetDevice()); err != nil {
			return nil, err
		}
	}
	c, err := s.takeChallenge(ctx, m.GetChallengeId())
	if err != nil {
		return nil, err
	}
	switch {
	case c.Purpose == "add" && authed && id.UserID == c.UserID:
	case c.Purpose == "signup" && !authed:
	default:
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("passkey challenge does not belong to this request"))
	}
	if c.Purpose == "signup" { // the account is created in this step, so this is the one that counts
		if err := s.allowSignup(ctx, s.clientIP(ctx, req.Peer(), req.Header())); err != nil {
			return nil, err
		}
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes([]byte(m.GetCredentialJson()))
	if err != nil {
		return nil, invalid("invalid passkey response")
	}
	cred, err := s.wa.CreateCredential(waUser{id: c.UserID, name: c.Email, display: c.DisplayName}, c.Data, parsed)
	if err != nil {
		s.log.InfoContext(ctx, "passkey registration rejected", "err", err)
		return nil, invalid("passkey verification failed")
	}
	pk := passkeyParams(c.UserID, cred, pkName)
	res := connect.NewResponse(&v1.FinishPasskeyRegistrationResponse{})
	if c.Purpose == "add" {
		err = s.q.CreatePasskey(ctx, pk)
	} else {
		var d db.Device
		err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
			if _, err := users.Create(ctx, q, c.UserID, c.Email, nil, c.DisplayName, s.Quota, s.MaxAccounts); err != nil {
				return err
			}
			if err := q.CreatePasskey(ctx, pk); err != nil {
				return err
			}
			var err error
			res.Msg.Session, d, err = s.tokens.Issue(ctx, q, c.UserID, dev, false)
			return err
		})
		if err == nil {
			Deliver(res.Header(), res.Msg.Session, d.Platform)
		}
	}
	if errors.Is(err, users.ErrEmailTaken) {
		return nil, emailTaken()
	}
	if errors.Is(err, users.ErrAccountLimit) {
		return nil, errAccountLimit()
	}
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return nil, connect.NewError(connect.CodeAlreadyExists, errors.New("this passkey is already registered"))
	}
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	return res, nil
}

func passkeyParams(userID pgtype.UUID, c *webauthn.Credential, name string) db.CreatePasskeyParams {
	tr := make([]string, 0, len(c.Transport)) // non-nil: the column is NOT NULL
	for _, t := range c.Transport {
		tr = append(tr, string(t))
	}
	aaguid := c.Authenticator.AAGUID
	if aaguid == nil {
		aaguid = []byte{}
	}
	return db.CreatePasskeyParams{
		UserID: userID, CredentialID: c.ID, PublicKey: c.PublicKey, SignCount: int64(c.Authenticator.SignCount),
		Transports: tr, Aaguid: aaguid, BackupEligible: c.Flags.BackupEligible, BackupState: c.Flags.BackupState,
		AttestationType: c.AttestationType, Name: name,
	}
}

// BeginPasskeyLogin implements AuthService.BeginPasskeyLogin. It always starts a discoverable login
// (resident keys are required at registration), so the response never reveals whether an email exists.
func (s *Service) BeginPasskeyLogin(ctx context.Context, _ *connect.Request[v1.BeginPasskeyLoginRequest]) (*connect.Response[v1.BeginPasskeyLoginResponse], error) {
	assertion, sd, err := s.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	chID, err := s.saveChallenge(ctx, pgtype.UUID{}, ceremony{Purpose: "login", Data: *sd})
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	opts, err := json.Marshal(assertion.Response)
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.BeginPasskeyLoginResponse{ChallengeId: chID, OptionsJson: string(opts)}), nil
}

// FinishPasskeyLogin implements AuthService.FinishPasskeyLogin.
func (s *Service) FinishPasskeyLogin(ctx context.Context, req *connect.Request[v1.FinishPasskeyLoginRequest]) (*connect.Response[v1.FinishPasskeyLoginResponse], error) {
	m := req.Msg
	dev, err := ValidateDevice(m.GetDevice())
	if err != nil {
		return nil, err
	}
	c, err := s.takeChallenge(ctx, m.GetChallengeId())
	if err != nil {
		return nil, err
	}
	failed := unauthenticated("passkey sign-in failed")
	if c.Purpose != "login" {
		return nil, failed
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes([]byte(m.GetCredentialJson()))
	if err != nil {
		return nil, failed
	}
	user, cred, err := s.wa.ValidatePasskeyLogin(func(rawID, userHandle []byte) (webauthn.User, error) {
		uid, err := s.q.GetPasskeyUser(ctx, rawID)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(uid.Bytes[:], userHandle) {
			return nil, errors.New("user handle does not match the credential's owner")
		}
		return s.loadUser(ctx, uid)
	}, c.Data, parsed)
	if err != nil {
		s.log.InfoContext(ctx, "passkey login rejected", "err", err)
		return nil, failed
	}
	if cred.Authenticator.CloneWarning {
		s.log.WarnContext(ctx, "passkey sign counter went backwards; possible cloned authenticator")
		return nil, failed
	}
	uid := user.(waUser).id
	var sess *v1.Session
	var d db.Device
	err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
		err := q.UpdatePasskeyUse(ctx, db.UpdatePasskeyUseParams{CredentialID: cred.ID, SignCount: int64(cred.Authenticator.SignCount), BackupState: cred.Flags.BackupState})
		if err != nil {
			return err
		}
		sess, d, err = s.tokens.Issue(ctx, q, uid, dev, true)
		return err
	})
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	res := connect.NewResponse(&v1.FinishPasskeyLoginResponse{Session: sess})
	Deliver(res.Header(), sess, d.Platform)
	return res, nil
}

// Reauthenticate confirms the signed-in user for a destructive action: their password, or for passkey-only
// accounts a fresh passkey assertion from BeginPasskeyLogin. Attempts are limited like logins, per user.
func (s *Service) Reauthenticate(ctx context.Context, userID pgtype.UUID, password, challengeID, credentialJSON string) error {
	failed := connect.NewError(connect.CodePermissionDenied, errors.New("could not confirm it is you: check your password or passkey"))
	if ok, err := Allow(ctx, s.vk, "rl:reauth:"+userID.String(), s.loginLimit); err != nil {
		return Internal(ctx, s.log, err)
	} else if !ok {
		return RateLimited("too many attempts, try again in a minute")
	}
	hash, err := s.q.GetPasswordHash(ctx, userID)
	if err != nil {
		return Internal(ctx, s.log, err)
	}
	if password != "" {
		if hash == nil || !VerifyPassword(*hash, password) {
			return failed
		}
		return nil
	}
	if challengeID == "" {
		return invalid("password or passkey assertion required")
	}
	c, err := s.takeChallenge(ctx, challengeID)
	if err != nil {
		return err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes([]byte(credentialJSON))
	if c.Purpose != "login" || err != nil {
		return failed
	}
	u, err := s.loadUser(ctx, userID)
	if err != nil {
		return Internal(ctx, s.log, err)
	}
	_, cred, err := s.wa.ValidatePasskeyLogin(func(_, userHandle []byte) (webauthn.User, error) {
		if !bytes.Equal(userHandle, u.id.Bytes[:]) {
			return nil, errors.New("the passkey belongs to another account")
		}
		return u, nil
	}, c.Data, parsed)
	if err != nil || cred.Authenticator.CloneWarning {
		s.log.InfoContext(ctx, "reauthentication passkey rejected", "err", err)
		return failed
	}
	err = s.q.UpdatePasskeyUse(ctx, db.UpdatePasskeyUseParams{CredentialID: cred.ID, SignCount: int64(cred.Authenticator.SignCount), BackupState: cred.Flags.BackupState})
	if err != nil {
		return Internal(ctx, s.log, err)
	}
	return nil
}
