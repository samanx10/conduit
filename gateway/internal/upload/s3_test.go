package upload

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// AWS's published SigV4 example ("Example: GET Object", Amazon S3 API
// reference, Authenticating Requests: Using the Authorization Header). The
// Python worker's signer is pinned by the same vector.
func TestSignV4KnownAnswer(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	signV4(req, EmptyPayloadHash, Credentials{
		AccessKeyID:     "AKIAIOSFODNN7EXAMPLE",
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	}, "us-east-1", time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, " +
		"Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("Authorization\n got %s\nwant %s", got, want)
	}
}

func TestURIEncode(t *testing.T) {
	if got := uriEncode("/b/acme/a b+c~.md", false); got != "/b/acme/a%20b%2Bc~.md" {
		t.Fatalf("got %s", got)
	}
	if got := uriEncode("a/b", true); got != "a%2Fb" {
		t.Fatalf("got %s", got)
	}
}

// fakeS3 is a tiny S3: it checks that each request is signed and that the
// signed payload hash matches the body, and keeps objects by host + path.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	hosts   []string
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=test-access/") || r.Header.Get("X-Amz-Date") == "" {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<Error>secret-in-body</Error>"))
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hosts = append(f.hosts, r.Host)
	id := r.Host + r.URL.EscapedPath()
	switch r.Method {
	case http.MethodPut:
		if r.Header.Get("X-Amz-Content-Sha256") != sha256Hex(body) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.objects[id] = body
	case http.MethodGet:
		b, ok := f.objects[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(b)
	case http.MethodDelete:
		// A DELETE signs the empty payload, and S3 answers 204 whether or not
		// the object existed.
		if r.Header.Get("X-Amz-Content-Sha256") != EmptyPayloadHash || len(body) != 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		delete(f.objects, id)
		w.WriteHeader(http.StatusNoContent)
	}
}

// snapshot copies the state under the lock: the handler runs on the
// server's goroutines.
func (f *fakeS3) snapshot() (map[string][]byte, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	objs := make(map[string][]byte, len(f.objects))
	for k, v := range f.objects {
		objs[k] = v
	}
	return objs, append([]string(nil), f.hosts...)
}

func newFake(t *testing.T) (*fakeS3, *httptest.Server) {
	f := &fakeS3{objects: map[string][]byte{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

var testCreds = Credentials{AccessKeyID: "test-access", SecretAccessKey: "test-secret"}

func TestS3StoragePathStyle(t *testing.T) {
	ctx := context.Background()
	f, srv := newFake(t)
	st, err := NewS3Storage(S3Config{Endpoint: srv.URL, Bucket: "uploads", Prefix: "conduit/", PathStyle: true, Creds: testCreds})
	if err != nil {
		t.Fatal(err)
	}
	uri, err := st.Put(ctx, "acme/abc.md", strings.NewReader("# hi"))
	if err != nil {
		t.Fatal(err)
	}
	if uri != "s3://uploads/conduit/acme/abc.md" {
		t.Fatalf("uri %q", uri)
	}
	if objs, _ := f.snapshot(); objs[strings.TrimPrefix(srv.URL, "http://")+"/uploads/conduit/acme/abc.md"] == nil {
		t.Fatalf("object not stored path-style: %v", objs)
	}
	b, err := st.get(ctx, uri)
	if err != nil || string(b) != "# hi" {
		t.Fatalf("get %q %v", b, err)
	}
	if err := st.Delete(ctx, uri); err != nil {
		t.Fatal(err)
	}
	if objs, _ := f.snapshot(); len(objs) != 0 {
		t.Fatal("delete left the object")
	}
	if err := st.Delete(ctx, uri); err != nil {
		t.Fatalf("a retried delete must succeed: %v", err)
	}
	if err := st.Delete(ctx, "s3://other-bucket/conduit/acme/abc.md"); !errors.Is(err, ErrForeignURI) {
		t.Fatalf("must refuse an object outside its bucket as foreign, got %v", err)
	}
	if err := st.Delete(ctx, "/etc/passwd"); !errors.Is(err, ErrForeignURI) {
		t.Fatalf("must refuse a local path as foreign, got %v", err)
	}
}

func TestS3StorageVirtualHosted(t *testing.T) {
	f, srv := newFake(t)
	addr := srv.Listener.Addr().String()
	// Resolve every host to the fake, the way DNS resolves bucket.endpoint.
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}}
	st, err := NewS3Storage(S3Config{Endpoint: "http://s3.example.test", Bucket: "uploads", Creds: testCreds, HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	uri, err := st.Put(context.Background(), "acme/x.txt", strings.NewReader("text"))
	if err != nil || uri != "s3://uploads/acme/x.txt" {
		t.Fatalf("%q %v", uri, err)
	}
	if _, hosts := f.snapshot(); hosts[0] != "uploads.s3.example.test" {
		t.Fatalf("host %q", hosts[0])
	}
}

func TestS3StorageErrors(t *testing.T) {
	_, srv := newFake(t)
	st, err := NewS3Storage(S3Config{Endpoint: srv.URL, Bucket: "uploads", PathStyle: true,
		Creds: Credentials{AccessKeyID: "wrong", SecretAccessKey: "s"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Put(context.Background(), "acme/x.txt", strings.NewReader("text"))
	if err == nil || !strings.Contains(err.Error(), "403") || strings.Contains(err.Error(), "secret-in-body") {
		t.Fatalf("want a status-only error, got %v", err)
	}

	bad := []S3Config{
		{Endpoint: srv.URL, Creds: testCreds},                                    // no bucket
		{Endpoint: srv.URL, Bucket: "b"},                                         // no credentials
		{Endpoint: "ftp://x", Bucket: "b", Creds: testCreds},                     // scheme
		{Endpoint: "https://u:p@s3.example.test", Bucket: "b", Creds: testCreds}, // creds in URL
	}
	for i, c := range bad {
		if _, err := NewS3Storage(c); err == nil {
			t.Errorf("config %d: want an error", i)
		}
	}
	aws, err := NewS3Storage(S3Config{Bucket: "b", Region: "eu-west-1", Creds: testCreds})
	if err != nil || aws.endpoint.String() != "https://s3.eu-west-1.amazonaws.com" {
		t.Fatalf("default endpoint %v %v", aws, err)
	}
}

// TestS3StorageMinIO runs against a real S3-compatible server, which checks
// the signatures for real. It needs S3_TEST_ENDPOINT, S3_TEST_ACCESS_KEY and
// S3_TEST_SECRET_KEY (docs/DEVELOPMENT.md: `docker compose --profile s3 up -d
// --wait s3`, SeaweedFS); it skips otherwise.
func TestS3StorageMinIO(t *testing.T) {
	endpoint := os.Getenv("S3_TEST_ENDPOINT")
	if endpoint == "" {
		t.Skip("S3_TEST_ENDPOINT not set")
	}
	ctx := context.Background()
	creds := Credentials{AccessKeyID: os.Getenv("S3_TEST_ACCESS_KEY"), SecretAccessKey: os.Getenv("S3_TEST_SECRET_KEY")}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	bucket := "conduit-test-" + hex.EncodeToString(suffix)

	st, err := NewS3Storage(S3Config{Endpoint: endpoint, Bucket: bucket, PathStyle: true, Creds: creds})
	if err != nil {
		t.Fatal(err)
	}
	bucketReq := func(method string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, method, strings.TrimRight(endpoint, "/")+"/"+bucket, http.NoBody)
		signV4(req, EmptyPayloadHash, creds, "us-east-1", time.Now())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			t.Fatalf("%s bucket: %d", method, resp.StatusCode)
		}
	}
	bucketReq(http.MethodPut)
	t.Cleanup(func() { bucketReq(http.MethodDelete) })

	payload := "# Runbook\n\nRestart the VPN gateway, then check the tunnel. ünïcode"
	uri, err := st.Put(ctx, "acme/doc one.md", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if uri != "s3://"+bucket+"/acme/doc one.md" {
		t.Fatalf("uri %q", uri)
	}
	got, err := st.get(ctx, uri)
	if err != nil || string(got) != payload {
		t.Fatalf("round trip %q %v", got, err)
	}
	wrong, _ := NewS3Storage(S3Config{Endpoint: endpoint, Bucket: bucket, PathStyle: true,
		Creds: Credentials{AccessKeyID: creds.AccessKeyID, SecretAccessKey: "not-the-secret"}})
	if _, err := wrong.get(ctx, uri); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("a bad signature must be refused, got %v", err)
	}
	if err := st.Delete(ctx, uri); err != nil {
		t.Fatal(err)
	}
	if _, err := st.get(ctx, uri); err == nil {
		t.Fatal("object still there after delete")
	}
}

func TestNewTrigger(t *testing.T) {
	for _, kind := range []string{"", "poll"} {
		if tr, err := NewTrigger(kind); err != nil || tr == nil {
			t.Fatalf("%q: %v", kind, err)
		}
	}
	for _, kind := range []string{"cloudrun-job", "pubsub"} {
		if _, err := NewTrigger(kind); err == nil {
			t.Fatalf("%q must fail at startup", kind)
		}
	}
}
