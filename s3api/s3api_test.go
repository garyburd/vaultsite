package s3api

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/garyburd/vaultsite/deploy"
)

// fakeS3 serves one bucket, listing two keys per page.
type fakeS3 struct {
	objects map[string]string
	headers map[string]http.Header
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/bucket"), "/")
	q := r.URL.Query()
	switch {
	case r.Method == "GET" && q.Get("list-type") == "2":
		var keys []string
		for _, k := range slices.Sorted(maps.Keys(f.objects)) {
			if strings.HasPrefix(k, q.Get("prefix")) && k > q.Get("continuation-token") {
				keys = append(keys, k)
			}
		}
		more := len(keys) > 2
		if more {
			keys = keys[:2]
		}
		fmt.Fprintf(w, "<ListBucketResult><IsTruncated>%v</IsTruncated>", more)
		if more {
			fmt.Fprintf(w, "<NextContinuationToken>%s</NextContinuationToken>", keys[1])
		}
		for _, k := range keys {
			fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size><ETag>&quot;e&quot;</ETag></Contents>", k, len(f.objects[k]))
		}
		fmt.Fprint(w, "</ListBucketResult>")
	case r.Method == "PUT":
		data, _ := io.ReadAll(r.Body)
		f.objects[key], f.headers[key] = string(data), r.Header
	case r.Method == "POST" && q.Has("delete"):
		var in struct {
			Object []struct{ Key string }
		}
		if err := xml.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		fmt.Fprint(w, "<DeleteResult>")
		for _, o := range in.Object {
			delete(f.objects, o.Key)
			fmt.Fprintf(w, "<Deleted><Key>%s</Key></Deleted>", o.Key)
		}
		fmt.Fprint(w, "</DeleteResult>")
	default:
		http.Error(w, "unexpected request", 400)
	}
}

func start(t *testing.T, objects ...string) (*fakeS3, *s3.Client) {
	f := &fakeS3{objects: map[string]string{}, headers: map[string]http.Header{}}
	for _, k := range objects {
		f.objects[k] = "old"
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, s3.New(s3.Options{
		Region:       "auto",
		BaseEndpoint: aws.String(srv.URL),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider("id", "secret", ""),
	})
}

func (f *fakeS3) keys() string {
	return strings.Join(slices.Sorted(maps.Keys(f.objects)), " ")
}

func list(t *testing.T, b *Bucket) string {
	t.Helper()
	objects, err := b.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, o := range objects {
		keys = append(keys, o.Key)
	}
	return strings.Join(keys, " ")
}

func TestWhole(t *testing.T) {
	ctx := context.Background()
	f, client := start(t, "a", "b", "c/d", "e")
	b := New(client, "bucket")
	if got := list(t, b); got != "a b c/d e" {
		t.Errorf("List = %s", got)
	}
	if err := b.Put(ctx, "new/x", strings.NewReader("data"), deploy.Meta{ContentType: "text/css", CacheControl: "no-cache"}); err != nil {
		t.Fatal(err)
	}
	if h := f.headers["new/x"]; h.Get("Content-Type") != "text/css" || h.Get("Cache-Control") != "no-cache" {
		t.Errorf("headers = %v", h)
	}
	deleted, err := b.Delete(ctx, []string{"a", "c/d"})
	if err != nil || strings.Join(deleted, " ") != "a c/d" || f.keys() != "b e new/x" {
		t.Errorf("Delete = %q, %v; objects = %s", deleted, err, f.keys())
	}
}

// TestPrefixed checks that a bucket shared by sites keeps them apart, even
// when one site's name starts with another's.
func TestPrefixed(t *testing.T) {
	ctx := context.Background()
	f, client := start(t, "example.com/aa/1.jpg", "example.com/aa/2.jpg", "example.com/bb/3.jpg", "example.com.au/aa/1.jpg", "other.com/aa/1.jpg", "top.jpg")
	b, err := NewPrefixed(client, "bucket", "_media/", "example.com/")
	if err != nil {
		t.Fatal(err)
	}
	if got := list(t, b); got != "_media/aa/1.jpg _media/aa/2.jpg _media/bb/3.jpg" {
		t.Errorf("List = %s", got)
	}
	if err := b.Put(ctx, "_media/cc/4.jpg", strings.NewReader("new"), deploy.Meta{}); err != nil {
		t.Fatal(err)
	}
	deleted, err := b.Delete(ctx, []string{"_media/aa/1.jpg", "_media/bb/3.jpg"})
	if err != nil || strings.Join(deleted, " ") != "_media/aa/1.jpg _media/bb/3.jpg" {
		t.Errorf("Delete = %q, %v", deleted, err)
	}
	want := "example.com.au/aa/1.jpg example.com/aa/2.jpg example.com/cc/4.jpg other.com/aa/1.jpg top.jpg"
	if f.keys() != want {
		t.Errorf("objects = %s\nwant %s", f.keys(), want)
	}

	// A key that is not local could name another site's object.
	if err := b.Put(ctx, "other.com/x", strings.NewReader("x"), deploy.Meta{}); err == nil {
		t.Error("Put accepted a key outside the local prefix")
	}
	if _, err := b.Delete(ctx, []string{"_media/aa/2.jpg", "other.com/aa/1.jpg"}); err == nil {
		t.Error("Delete accepted a key outside the local prefix")
	}
	if f.keys() != want {
		t.Errorf("rejected calls changed the bucket: %s", f.keys())
	}
}

func TestPrefixedErrors(t *testing.T) {
	for _, stored := range []string{"", "/", "example.com"} {
		if _, err := NewPrefixed(nil, "bucket", "_media/", stored); err == nil {
			t.Errorf("NewPrefixed accepted the stored prefix %q", stored)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestDeleteCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	client := s3.New(s3.Options{
		Region:           "auto",
		BaseEndpoint:     aws.String("https://example.invalid"),
		UsePathStyle:     true,
		Credentials:      credentials.NewStaticCredentialsProvider("id", "secret", ""),
		RetryMaxAttempts: 1,
		HTTPClient: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			cancel()
			return nil, context.Canceled
		}),
	})
	keys := make([]string, deleteBatch+1)
	for i := range keys {
		keys[i] = fmt.Sprintf("k%d", i)
	}
	b := New(client, "bucket")
	if _, err := b.Delete(ctx, keys); err == nil {
		t.Fatal("Delete succeeded with a canceled context")
	}
	if calls != 1 {
		t.Errorf("%d DeleteObjects calls, want 1", calls)
	}
}
