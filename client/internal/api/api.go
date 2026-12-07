// Package api is the desktop client's connection to the server: ConnectRPC (binary protobuf) with a Bearer
// token on every call, plus plain HTTP for the presigned chunk URLs.
package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
)

// TokenSource returns a valid access token, refreshing it when needed.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// Client implements the sync engine's API against a server. Namespace "" is the user's own root namespace
// (shared namespaces arrive in CP8).
type Client struct {
	http   *http.Client
	tokens TokenSource
	files  syncvaultv1connect.FileServiceClient
	upload syncvaultv1connect.UploadServiceClient
	sync   syncvaultv1connect.SyncServiceClient
}

// New returns a Client for the server at baseURL.
func New(baseURL string, tokens TokenSource) *Client {
	hc := &http.Client{Transport: http.DefaultTransport}
	opts := []connect.ClientOption{connect.WithInterceptors(bearer{tokens})}
	baseURL = strings.TrimRight(baseURL, "/")
	return &Client{
		http:   hc,
		tokens: tokens,
		files:  syncvaultv1connect.NewFileServiceClient(hc, baseURL, opts...),
		upload: syncvaultv1connect.NewUploadServiceClient(hc, baseURL, opts...),
		sync:   syncvaultv1connect.NewSyncServiceClient(hc, baseURL, opts...),
	}
}

type bearer struct{ tokens TokenSource }

// WrapUnary adds the token to unary calls.
func (b bearer) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		tok, err := b.tokens.Token(ctx)
		if err != nil {
			return nil, connect.NewError(connect.CodeUnauthenticated, err)
		}
		req.Header().Set("Authorization", "Bearer "+tok)
		res, err := next(ctx, req)
		if connect.CodeOf(err) != connect.CodeUnauthenticated || !b.invalidate() {
			return res, err
		}
		// The token was revoked or expired early: refresh now and retry once.
		if tok, err = b.tokens.Token(ctx); err != nil {
			return nil, connect.NewError(connect.CodeUnauthenticated, err)
		}
		req.Header().Set("Authorization", "Bearer "+tok)
		return next(ctx, req)
	}
}

// invalidate drops a cached token if the TokenSource supports it, reporting whether it did.
func (b bearer) invalidate() bool {
	inv, ok := b.tokens.(interface{ Invalidate() })
	if ok {
		inv.Invalidate()
	}
	return ok
}

// WrapStreamingClient adds the token to streams.
func (b bearer) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		conn := next(ctx, spec)
		if tok, err := b.tokens.Token(ctx); err == nil {
			conn.RequestHeader().Set("Authorization", "Bearer "+tok)
		}
		return conn
	}
}

// WrapStreamingHandler is unused on the client.
func (b bearer) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}

func call[Req, Res any](ctx context.Context, f func(context.Context, *connect.Request[Req]) (*connect.Response[Res], error), m *Req) (*Res, error) {
	res, err := f(ctx, connect.NewRequest(m))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

// ListFolder lists a folder ("" is the root).
func (c *Client) ListFolder(ctx context.Context, folderID string) ([]*v1.FileInfo, error) {
	res, err := call(ctx, c.files.ListFolder, &v1.ListFolderRequest{FolderId: folderID})
	return res.GetEntries(), err
}

// Stat returns a file's current state.
func (c *Client) Stat(ctx context.Context, fileID string) (*v1.FileInfo, error) {
	res, err := call(ctx, c.files.Stat, &v1.StatRequest{FileId: fileID})
	return res.GetFile(), err
}

// CreateFolder creates a folder.
func (c *Client) CreateFolder(ctx context.Context, parentID, name string) (*v1.FileInfo, error) {
	res, err := call(ctx, c.files.CreateFolder, &v1.CreateFolderRequest{ParentId: parentID, Name: name})
	return res.GetFolder(), err
}

// Delete moves a file or folder to the trash.
func (c *Client) Delete(ctx context.Context, fileID string) error {
	_, err := call(ctx, c.files.Delete, &v1.DeleteRequest{FileId: fileID})
	return err
}

// Move renames or moves a file or folder within its namespace.
func (c *Client) Move(ctx context.Context, fileID, newParentID, newName string) (*v1.FileInfo, error) {
	res, err := call(ctx, c.files.Move, &v1.MoveRequest{FileId: fileID, NewParentId: newParentID, NewName: newName})
	return res.GetFile(), err
}

// GetDownloadPlan returns a file's chunks with presigned GET URLs.
func (c *Client) GetDownloadPlan(ctx context.Context, fileID string) (*v1.GetDownloadPlanResponse, error) {
	return call(ctx, c.files.GetDownloadPlan, &v1.GetDownloadPlanRequest{FileId: fileID})
}

// StartUpload opens an upload session.
func (c *Client) StartUpload(ctx context.Context, m *v1.StartUploadRequest) (*v1.StartUploadResponse, error) {
	return call(ctx, c.upload.StartUpload, m)
}

// GetUploadSession returns a session's status and missing chunks.
func (c *Client) GetUploadSession(ctx context.Context, id string) (*v1.GetUploadSessionResponse, error) {
	return call(ctx, c.upload.GetUploadSession, &v1.GetUploadSessionRequest{SessionId: id})
}

// CommitUpload commits an upload session.
func (c *Client) CommitUpload(ctx context.Context, id string) (*v1.CommitUploadResponse, error) {
	return call(ctx, c.upload.CommitUpload, &v1.CommitUploadRequest{SessionId: id})
}

// ListChanges returns the change log after since.
func (c *Client) ListChanges(ctx context.Context, since int64) (*v1.ListChangesResponse, error) {
	return call(ctx, c.sync.ListChanges, &v1.ListChangesRequest{SinceSeq: since})
}

// GetTreeHash returns a folder's Merkle hash and its children's.
func (c *Client) GetTreeHash(ctx context.Context, folderID string) (*v1.GetTreeHashResponse, error) {
	return call(ctx, c.sync.GetTreeHash, &v1.GetTreeHashRequest{FolderId: folderID})
}

// WatchChanges streams change notifications to fn until the stream ends or ctx is cancelled.
func (c *Client) WatchChanges(ctx context.Context, fn func(*v1.WatchChangesResponse)) error {
	stream, err := c.sync.WatchChanges(ctx, connect.NewRequest(&v1.WatchChangesRequest{}))
	if err != nil {
		return err
	}
	defer stream.Close()
	defer func() {
		if connect.CodeOf(stream.Err()) == connect.CodeUnauthenticated {
			bearer{c.tokens}.invalidate() // the reconnect then fetches a fresh token
		}
	}()
	for stream.Receive() {
		fn(stream.Msg())
	}
	if err := stream.Err(); err != nil {
		return err
	}
	return fmt.Errorf("api: change stream closed")
}

// PutBlob uploads a chunk to a presigned URL with exactly the headers the server signed.
func (c *Client) PutBlob(ctx context.Context, url string, headers map[string]string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	if res.StatusCode/100 != 2 {
		return &HTTPError{Status: res.StatusCode}
	}
	return nil
}

// GetBlob downloads a chunk from a presigned URL.
func (c *Client) GetBlob(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, &HTTPError{Status: res.StatusCode}
	}
	return io.ReadAll(io.LimitReader(res.Body, 8<<20)) // chunks are at most 4 MiB
}

// HTTPError is a non-2xx answer from the chunk store.
type HTTPError struct{ Status int }

func (e *HTTPError) Error() string { return fmt.Sprintf("chunk store answered HTTP %d", e.Status) }
