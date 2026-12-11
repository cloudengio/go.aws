// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package s3fs_test

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // ETag is MD5 in S3.
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloudeng.io/algo/ratecontrol"
	"cloudeng.io/aws/awstestutil"
	"cloudeng.io/aws/s3fs"
	"cloudeng.io/file/objstore"
	"cloudeng.io/file/objstore/objstoretest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

type mockS3Object struct {
	data []byte
	etag string
}

// mockS3Client implements s3fs.Client with S3-faithful conditional PutObject
// (If-Match / If-None-Match) and conditional DeleteObject (If-Match) semantics.
// Each method reports a done context, as the SDK's own client does and as
// objstoretest.Run requires of a Store.
type mockS3Client struct {
	mu      sync.Mutex
	objects map[string]mockS3Object
}

func newMockS3Client() *mockS3Client {
	return &mockS3Client{objects: make(map[string]mockS3Object)}
}

func etagFor(data []byte) string {
	sum := md5.Sum(data) //nolint:gosec
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func s3StatusErr(code int, errCode string) error {
	return &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: code}},
		Err:      &smithy.GenericAPIError{Code: errCode, Message: errCode},
	}
}

func (m *mockS3Client) GetObject(ctx context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	obj, ok := m.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &types.NoSuchKey{Message: aws.String("not found")}
	}
	cp := bytes.Clone(obj.data)
	return &s3.GetObjectOutput{
		Body: io.NopCloser(bytes.NewReader(cp)),
		ETag: aws.String(obj.etag),
	}, nil
}

func (m *mockS3Client) HeadObject(ctx context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	obj, ok := m.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &types.NotFound{Message: aws.String("not found")}
	}
	return &s3.HeadObjectOutput{
		ETag:          aws.String(obj.etag),
		ContentLength: aws.Int64(int64(len(obj.data))),
	}, nil
}

func (m *mockS3Client) PutObject(ctx context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := aws.ToString(in.Key)
	cur, exists := m.objects[key]
	if aws.ToString(in.IfNoneMatch) == "*" && exists {
		return nil, s3StatusErr(http.StatusPreconditionFailed, "PreconditionFailed")
	}
	if in.IfMatch != nil {
		if !exists {
			return nil, s3StatusErr(http.StatusNotFound, "NoSuchKey")
		}
		if cur.etag != aws.ToString(in.IfMatch) {
			return nil, s3StatusErr(http.StatusPreconditionFailed, "PreconditionFailed")
		}
	}
	etag := etagFor(data)
	m.objects[key] = mockS3Object{data: data, etag: etag}
	return &s3.PutObjectOutput{ETag: aws.String(etag)}, nil
}

func (m *mockS3Client) DeleteObject(ctx context.Context, in *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := aws.ToString(in.Key)
	cur, exists := m.objects[key]
	if in.IfMatch != nil {
		if !exists {
			return nil, s3StatusErr(http.StatusNotFound, "NoSuchKey")
		}
		if cur.etag != aws.ToString(in.IfMatch) {
			return nil, s3StatusErr(http.StatusPreconditionFailed, "PreconditionFailed")
		}
	}
	delete(m.objects, key)
	return &s3.DeleteObjectOutput{}, nil
}

func (m *mockS3Client) ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := aws.ToString(in.Prefix)
	var keys []string
	for k := range m.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)

	start := 0
	if in.ContinuationToken != nil {
		for i, k := range keys {
			if k > aws.ToString(in.ContinuationToken) {
				start = i
				break
			}
			if i == len(keys)-1 {
				start = len(keys)
			}
		}
	}
	maxKeys := len(keys) - start
	if in.MaxKeys != nil && int(*in.MaxKeys) < maxKeys {
		maxKeys = int(*in.MaxKeys)
	}
	end := start + maxKeys
	var contents []types.Object
	for _, k := range keys[start:end] {
		contents = append(contents, types.Object{Key: aws.String(k)})
	}
	truncated := end < len(keys)
	var nextToken *string
	if truncated && len(contents) > 0 {
		nextToken = contents[len(contents)-1].Key
	}
	return &s3.ListObjectsV2Output{
		Contents:              contents,
		IsTruncated:           aws.Bool(truncated),
		NextContinuationToken: nextToken,
	}, nil
}

func (m *mockS3Client) GetBucketAcl(_ context.Context, _ *s3.GetBucketAclInput, _ ...func(*s3.Options)) (*s3.GetBucketAclOutput, error) { //nolint:revive
	panic("not implemented")
}

func (m *mockS3Client) DeleteObjects(_ context.Context, _ *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	panic("not implemented")
}

func TestStore(t *testing.T) {
	var seq atomic.Int64
	newStore := func(opts ...s3fs.Option) func(t *testing.T) objstore.Store {
		return func(t *testing.T) objstore.Store {
			t.Helper()
			prefix := fmt.Sprintf("objstore-test-%d", seq.Add(1))
			o := append([]s3fs.Option{s3fs.WithS3Client(newMockS3Client()), s3fs.WithScanSize(2)}, opts...)
			return s3fs.NewStore(aws.Config{}, "bucket-a", prefix, o...)
		}
	}

	t.Run("ConditionalDelete", func(t *testing.T) {
		s := newStore()(t)
		if got, want := s.Scope(), objstore.ScopeGlobal; got != want {
			t.Fatalf("Scope() = %v, want %v", got, want)
		}
		objstoretest.Run(t, newStore())
	})

	t.Run("NoConditionalDelete", func(t *testing.T) {
		s := newStore(s3fs.WithConditionalDelete(false))(t)
		if got, want := s.Scope(), objstore.ScopeProcess; got != want {
			t.Fatalf("Scope() = %v, want %v", got, want)
		}
		objstoretest.Run(t, newStore(s3fs.WithConditionalDelete(false)))
	})
}

// failingClient fails ListObjectsV2 after the first page.
type failingClient struct {
	*mockS3Client
	errList error
	pages   int
}

func (f *failingClient) ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	f.pages++
	if f.pages > 1 {
		return nil, f.errList
	}
	return f.mockS3Client.ListObjectsV2(ctx, in, opts...)
}

func TestStoreListError(t *testing.T) {
	ctx := t.Context()
	boom := errors.New("boom")
	client := &failingClient{mockS3Client: newMockS3Client(), errList: boom}
	s := s3fs.NewStore(aws.Config{}, "b", "p", s3fs.WithS3Client(client), s3fs.WithScanSize(1))
	for _, k := range []string{"a", "b", "c"} {
		if _, err := s.Put(ctx, k, []byte(k), objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	var keys []string
	var gotErr error
	for k, err := range s.List(ctx, "") {
		if err != nil {
			gotErr = err
			break
		}
		keys = append(keys, k)
	}
	if !errors.Is(gotErr, boom) || !strings.Contains(gotErr.Error(), "List") {
		t.Errorf("got %v, want a wrapped boom from List", gotErr)
	}
	if got, want := keys, []string{"a"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestStoreScanSizeClamped(t *testing.T) {
	ctx := t.Context()
	for _, size := range []int{-5, 0, 1, 5000} {
		s := s3fs.NewStore(aws.Config{}, "b", "p", s3fs.WithS3Client(newMockS3Client()), s3fs.WithScanSize(size))
		for _, k := range []string{"a", "b"} {
			if _, err := s.Put(ctx, k, []byte(k), objstore.PutOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		n := 0
		for _, err := range s.List(ctx, "") {
			if err != nil {
				t.Fatalf("size %v: %v", size, err)
			}
			n++
		}
		if n != 2 {
			t.Errorf("size %v: got %v keys, want 2", size, n)
		}
	}
}

func TestStoreTakeContention(t *testing.T) {
	for _, conditional := range []bool{true, false} {
		ctx := t.Context()
		s := s3fs.NewStore(aws.Config{}, "b", "p", s3fs.WithS3Client(newMockS3Client()), s3fs.WithConditionalDelete(conditional))
		if _, err := s.Put(ctx, "k", []byte("v"), objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var won atomic.Int64
		for range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := s.Take(ctx, "k"); err == nil {
					won.Add(1)
				} else if !errors.Is(err, objstore.ErrNotExist) {
					t.Errorf("conditional=%v: %v", conditional, err)
				}
			}()
		}
		wg.Wait()
		if got := won.Load(); got != 1 {
			t.Errorf("conditional=%v: %v Takes succeeded, want 1", conditional, got)
		}
	}
}

func TestStoreDistributedLocker(t *testing.T) {
	ctx := t.Context()
	client := newMockS3Client()
	locker := objstore.NewLeaseLocker(objstore.NewMemory(), "locks/", time.Minute,
		objstore.WithLeaseBackoff(fastLeasePoll))
	newStore := func(opts ...s3fs.Option) *s3fs.Store {
		o := append([]s3fs.Option{s3fs.WithS3Client(client), s3fs.WithStoreLocker(locker)}, opts...)
		return s3fs.NewStore(aws.Config{}, "b", "p", o...)
	}
	if got, want := newStore(s3fs.WithConditionalDelete(false)).Scope(), objstore.ScopeGlobal; got != want {
		t.Errorf("Scope() = %v, want %v", got, want)
	}
	a, b := newStore(s3fs.WithConditionalDelete(false)), newStore(s3fs.WithConditionalDelete(false))
	if _, err := a.Put(ctx, "k", []byte("v"), objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var won atomic.Int64
	for i := range 8 {
		wg.Add(1)
		s := []*s3fs.Store{a, b}[i%2]
		go func() {
			defer wg.Done()
			if _, err := s.Take(ctx, "k"); err == nil {
				won.Add(1)
			} else if !errors.Is(err, objstore.ErrNotExist) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := won.Load(); got != 1 {
		t.Errorf("%v Takes succeeded, want 1", got)
	}
}

func TestStoreLockContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s := s3fs.NewStore(aws.Config{}, "b", "p", s3fs.WithS3Client(newMockS3Client()), s3fs.WithConditionalDelete(false))
	if _, err := s.Put(ctx, "k", nil, objstore.PutOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want Canceled", err)
	}
}

func TestStoreLocalstack(t *testing.T) {
	awstestutil.SkipAWSTests(t)
	cfg := awstestutil.DefaultAWSConfig()
	client := awsInstance.S3(cfg)
	ctx := t.Context()

	// Localstack 3.1.0 does not enforce S3 conditional PutObject/DeleteObject
	// headers (If-Match/If-None-Match), so exercise basic Store operations.
	s := s3fs.NewStore(cfg, "bucket-a", "objstore-localstack", s3fs.WithS3Client(client))
	v, err := s.Put(ctx, "a/b", []byte("hello"), objstore.PutOptions{})
	if err != nil || v == "" {
		t.Fatalf("Put: %q, %v", v, err)
	}
	data, gv, err := s.Get(ctx, "a/b")
	if err != nil || string(data) != "hello" || gv != v {
		t.Fatalf("Get: %q, %q, %v", data, gv, err)
	}
	var keys []string
	for k, err := range s.List(ctx, "a/") {
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		keys = append(keys, k)
	}
	if !slices.Equal(keys, []string{"a/b"}) {
		t.Fatalf("List = %v, want [a/b]", keys)
	}
	taken, err := s.Take(ctx, "a/b")
	if err != nil || string(taken) != "hello" {
		t.Fatalf("Take: %q, %v", taken, err)
	}
	if _, _, err := s.Get(ctx, "a/b"); err == nil {
		t.Fatalf("Get after Take succeeded, expected error")
	}
}

// fastLeasePoll polls far more often than DefaultLeaseBackoff, so that a test
// waiting on a lease does not wait 50ms at a time.
func fastLeasePoll() ratecontrol.Backoff {
	return ratecontrol.NewExponentialBackoff(2*time.Millisecond, 1,
		ratecontrol.WithRandomizedDelays(true), ratecontrol.WithUnlimitedRetries(true))
}
