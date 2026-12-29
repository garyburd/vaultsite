// Package s3api implements deploy.Bucket for storage services that speak the
// S3 API, such as Amazon S3 and Cloudflare R2.
package s3api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/garyburd/vaultsite/deploy"
)

// Bucket is a bucket, or the part of one under a key prefix.
type Bucket struct {
	client *s3.Client
	name   string
	// The bucket stores a key that starts with local under stored instead.
	local, stored string
}

var _ deploy.Bucket = (*Bucket)(nil)

// New returns the whole of the bucket called name.
func New(client *s3.Client, name string) *Bucket {
	return &Bucket{client: client, name: name}
}

// NewPrefixed returns the part of the bucket called name under the prefix
// stored. The Bucket's keys start with the prefix local instead: with local
// "_media/" and stored "example.com/", the key "_media/a.jpg" is the object
// "example.com/a.jpg". No method reads or changes an object outside stored.
// Both prefixes must end in "/".
func NewPrefixed(client *s3.Client, name, local, stored string) (*Bucket, error) {
	for _, p := range []string{local, stored} {
		if !strings.HasSuffix(p, "/") || strings.Trim(p, "/") == "" {
			return nil, fmt.Errorf("bucket prefix %q does not name a directory", p)
		}
	}
	return &Bucket{client: client, name: name, local: local, stored: stored}, nil
}

// objectKey returns the key of the object that stores key.
func (b *Bucket) objectKey(key string) (string, error) {
	rest, ok := strings.CutPrefix(key, b.local)
	if !ok {
		return "", fmt.Errorf("key %q is not under %s", key, b.local)
	}
	return b.stored + rest, nil
}

// List implements deploy.Bucket.
func (b *Bucket) List(ctx context.Context) ([]deploy.Object, error) {
	in := &s3.ListObjectsV2Input{Bucket: aws.String(b.name)}
	if b.stored != "" {
		in.Prefix = aws.String(b.stored)
	}
	var out []deploy.Object
	p := s3.NewListObjectsV2Paginator(b.client, in)
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range page.Contents {
			rest, ok := strings.CutPrefix(aws.ToString(o.Key), b.stored)
			if !ok {
				return nil, fmt.Errorf("listing %s returned the key %q", b.stored, aws.ToString(o.Key))
			}
			out = append(out, deploy.Object{
				Key:     b.local + rest,
				Size:    aws.ToInt64(o.Size),
				ETag:    aws.ToString(o.ETag),
				ModTime: aws.ToTime(o.LastModified),
			})
		}
	}
	return out, nil
}

// Put implements deploy.Bucket. It uploads in a single part, which preserves
// MD5 ETags for unencrypted objects.
func (b *Bucket) Put(ctx context.Context, key string, body io.ReadSeeker, meta deploy.Meta) error {
	k, err := b.objectKey(key)
	if err != nil {
		return err
	}
	_, err = b.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:       aws.String(b.name),
		Key:          aws.String(k),
		Body:         body,
		ContentType:  aws.String(meta.ContentType),
		CacheControl: aws.String(meta.CacheControl),
	})
	return err
}

// deleteBatch is the most keys one DeleteObjects request may name.
const deleteBatch = 1000

// Delete implements deploy.Bucket.
func (b *Bucket) Delete(ctx context.Context, keys []string) ([]string, error) {
	ids := make([]types.ObjectIdentifier, len(keys))
	for i, key := range keys {
		k, err := b.objectKey(key)
		if err != nil {
			return nil, err
		}
		ids[i] = types.ObjectIdentifier{Key: aws.String(k)}
	}
	var deleted []string
	var errs []error
	for len(ids) > 0 {
		n := min(len(ids), deleteBatch)
		out, err := b.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: aws.String(b.name),
			Delete: &types.Delete{Objects: ids[:n]},
		})
		ids = ids[n:]
		if err != nil {
			errs = append(errs, err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		for _, d := range out.Deleted {
			deleted = append(deleted, b.local+strings.TrimPrefix(aws.ToString(d.Key), b.stored))
		}
		for _, e := range out.Errors {
			errs = append(errs, fmt.Errorf("%s: %s", aws.ToString(e.Key), aws.ToString(e.Message)))
		}
	}
	return deleted, errors.Join(errs...)
}
