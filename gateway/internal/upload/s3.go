package upload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// S3Config selects an S3-compatible bucket. The same settings work for AWS
// S3, Cloudflare R2 (Region "auto"), MinIO (path style) and Google Cloud
// Storage through its interoperability endpoint (https://storage.googleapis.com
// with HMAC keys).
type S3Config struct {
	// Endpoint is the service URL, e.g. https://s3.eu-west-1.amazonaws.com,
	// https://<account>.r2.cloudflarestorage.com, http://minio:9000. Empty
	// means AWS S3 in Region.
	Endpoint  string
	Region    string
	Bucket    string
	Prefix    string // optional key prefix inside the bucket, e.g. "conduit/"
	PathStyle bool   // bucket in the path (MinIO, most self-hosted stores) instead of the host
	Creds     Credentials
	HTTP      *http.Client
}

// S3Storage stores uploads as objects and hands the worker s3://bucket/key.
// The ingest worker reads the same URI with the same settings
// (ingest/ingest/storage.py).
type S3Storage struct {
	cfg      S3Config
	endpoint *url.URL
	now      func() time.Time
}

func NewS3Storage(cfg S3Config) (*S3Storage, error) {
	if cfg.Bucket == "" {
		return nil, errors.New("S3_BUCKET is required when STORAGE=s3")
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Creds.AccessKeyID == "" || cfg.Creds.SecretAccessKey == "" {
		return nil, errors.New("STORAGE=s3 needs AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY (any S3-compatible store's access key pair)")
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = "https://s3." + cfg.Region + ".amazonaws.com"
	}
	u, err := url.Parse(strings.TrimRight(cfg.Endpoint, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("S3_ENDPOINT must be an absolute http(s) URL")
	}
	if u.User != nil || u.RawQuery != "" {
		return nil, fmt.Errorf("S3_ENDPOINT must not carry credentials or a query")
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 60 * time.Second}
	}
	cfg.Prefix = strings.TrimLeft(cfg.Prefix, "/")
	return &S3Storage{cfg: cfg, endpoint: u, now: time.Now}, nil
}

// Describe is for the startup log: where uploads go, never the credentials.
func (s *S3Storage) Describe() string {
	return fmt.Sprintf("s3 endpoint=%s bucket=%s path_style=%t", s.endpoint.Redacted(), s.cfg.Bucket, s.cfg.PathStyle)
}

// Put buffers the object to sign its hash and send a Content-Length. The
// caller bounds the reader (UPLOAD_MAX_MB), so the buffer is bounded too.
func (s *S3Storage) Put(ctx context.Context, key string, r io.Reader) (string, error) {
	body, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	objectKey := s.cfg.Prefix + key
	req, err := s.request(ctx, http.MethodPut, objectKey, body)
	if err != nil {
		return "", err
	}
	if err := s.do(req, http.StatusOK); err != nil {
		return "", err
	}
	return "s3://" + s.cfg.Bucket + "/" + objectKey, nil
}

func (s *S3Storage) Delete(ctx context.Context, uri string) error {
	key, err := s.keyOf(uri)
	if err != nil {
		return err
	}
	req, err := s.request(ctx, http.MethodDelete, key, nil)
	if err != nil {
		return err
	}
	return s.do(req, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
}

// get reads an object back; tests use it, the gateway itself never reads.
func (s *S3Storage) get(ctx context.Context, uri string) ([]byte, error) {
	key, err := s.keyOf(uri)
	if err != nil {
		return nil, err
	}
	req, err := s.request(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("object storage unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("object storage returned %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

// keyOf accepts only URIs this storage wrote: s3://<our bucket>/<key>.
func (s *S3Storage) keyOf(uri string) (string, error) {
	prefix := "s3://" + s.cfg.Bucket + "/"
	key, ok := strings.CutPrefix(uri, prefix)
	if !ok || key == "" {
		return "", fmt.Errorf("%w: not an object in the upload bucket", ErrForeignURI)
	}
	return key, nil
}

func (s *S3Storage) request(ctx context.Context, method, key string, body []byte) (*http.Request, error) {
	u := *s.endpoint
	path := strings.TrimRight(u.Path, "/")
	if s.cfg.PathStyle {
		path += "/" + s.cfg.Bucket + "/" + key
	} else {
		u.Host = s.cfg.Bucket + "." + u.Host
		path += "/" + key
	}
	u.Path = path
	u.RawPath = uriEncode(path, false)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hash := EmptyPayloadHash
	if body != nil {
		hash = sha256Hex(body)
		req.ContentLength = int64(len(body))
	} else {
		req.Body = http.NoBody
		req.ContentLength = 0
	}
	signV4(req, hash, s.cfg.Creds, s.cfg.Region, s.now())
	return req, nil
}

// do sends req and maps the status. The response body is dropped: it can
// echo the request, and a storage error needs only its status in a log.
func (s *S3Storage) do(req *http.Request, ok ...int) error {
	resp, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("object storage unreachable: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	for _, code := range ok {
		if resp.StatusCode == code {
			return nil
		}
	}
	return fmt.Errorf("object storage returned %d for %s", resp.StatusCode, req.Method)
}
