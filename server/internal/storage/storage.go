// Package storage talks to the chunk store through the S3 API.
package storage

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// NewS3 returns a path-style S3 client for SeaweedFS, Garage or any S3-compatible store.
func NewS3(endpoint, region, accessKey, secretKey string) *s3.Client {
	return s3.New(s3.Options{
		BaseEndpoint: aws.String(endpoint),
		Region:       region,
		Credentials:  credentials.NewStaticCredentialsProvider(accessKey, secretKey, ""),
		UsePathStyle: true,
	})
}

// ErrNotFound means the object does not exist.
var ErrNotFound = errors.New("object not found")

// Object describes a stored chunk object.
type Object struct {
	Size     int64
	Encoding string // x-amz-meta-enc: "raw" or "zstd"
}

// Blob is the only way the server touches object storage, so SeaweedFS, Garage or a cloud bucket are
// interchangeable by config.
type Blob interface {
	// PresignPut returns a PUT URL and the headers the request must carry exactly (they are signed).
	// The store rejects the body if its SHA-256 differs from checksumSHA256 (base64).
	PresignPut(ctx context.Context, key, encoding, checksumSHA256 string, ttl time.Duration) (string, map[string]string, error)
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
	Head(ctx context.Context, key string) (Object, error)
	Delete(ctx context.Context, key string) error
}

// Key is the object key of a chunk: {namespace_id}/{hash[0:2]}/{hash}.
func Key(namespaceID, hash string) string { return namespaceID + "/" + hash[:2] + "/" + hash }

// S3 implements Blob. Server-side calls use the internal endpoint; presigned URLs are signed for the public
// endpoint clients reach (the Vite proxy in dev, Caddy in production), which forwards them with the Host kept.
type S3 struct {
	client  *s3.Client
	presign *s3.PresignClient
	bucket  string
}

// NewBlob returns the S3-backed Blob.
func NewBlob(internal, public *s3.Client, bucket string) *S3 {
	return &S3{client: internal, presign: s3.NewPresignClient(public), bucket: bucket}
}

func notFound(err error) bool {
	var re *awshttp.ResponseError
	return errors.As(err, &re) && re.HTTPStatusCode() == http.StatusNotFound
}

// EnsureBucket creates the bucket if it does not exist yet.
func (s *S3) EnsureBucket(ctx context.Context) error {
	err := s.Ping(ctx)
	if !notFound(err) {
		return err
	}
	_, err = s.client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &s.bucket})
	return err
}

// Ping checks the bucket is reachable (readiness).
func (s *S3) Ping(ctx context.Context) error {
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &s.bucket})
	return err
}

// PresignPut implements Blob.
func (s *S3) PresignPut(ctx context.Context, key, encoding, checksumSHA256 string, ttl time.Duration) (string, map[string]string, error) {
	req, err := s.presign.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: &s.bucket, Key: &key, Metadata: map[string]string{"enc": encoding}, ChecksumSHA256: &checksumSHA256,
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", nil, err
	}
	headers := map[string]string{}
	for k, v := range req.SignedHeader {
		if k != "Host" && len(v) > 0 {
			headers[strings.ToLower(k)] = v[0]
		}
	}
	return req.URL, headers, nil
}

// PresignGet implements Blob.
func (s *S3) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	req, err := s.presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

// Head implements Blob.
func (s *S3) Head(ctx context.Context, key string) (Object, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
	if notFound(err) {
		return Object{}, ErrNotFound
	}
	if err != nil {
		return Object{}, err
	}
	return Object{Size: aws.ToInt64(out.ContentLength), Encoding: out.Metadata["enc"]}, nil
}

// Delete implements Blob.
func (s *S3) Delete(ctx context.Context, key string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &key})
	return err
}
