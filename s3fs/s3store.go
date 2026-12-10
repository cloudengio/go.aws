// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package s3fs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"iter"
	"net/http"
	"strings"
	"sync"

	"cloudeng.io/file/objstore"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

var (
	_ objstore.ObjectFS = (*T)(nil)
	_ objstore.Store    = (*Store)(nil)
	_ objstore.Lister   = (*Store)(nil)
)

const (
	storeLockStripes = 64
	maxTakeAttempts  = 64
)

// Store is an objstore.Store and objstore.Lister backed by an S3 bucket and
// optional key prefix. Conditional writes use S3's PutObject If-Match /
// If-None-Match against the object's ETag. When conditional deletes are
// enabled (the default), Take uses DeleteObject with If-Match and Store
// reports objstore.ScopeGlobal; otherwise mutations are serialized in-process
// and Store reports objstore.ScopeProcess.
type Store struct {
	client            Client
	bucket            string
	prefix            string
	conditionalDelete bool
	scanSize          int32
	locks             [storeLockStripes]sync.Mutex
}

// NewStore creates a new Store backed by bucket and prefix in S3.
// If prefix is non-empty, a trailing '/' is ensured so keys are stored below
// prefix.
func NewStore(cfg aws.Config, bucket, prefix string, opts ...Option) *Store {
	o := options{
		delimiter:         '/',
		scanSize:          1000,
		prefetch:          DefaultPrefetch,
		conditionalDelete: true,
	}
	for _, fn := range opts {
		fn(&o)
	}
	client := o.client
	if client == nil {
		client = s3.NewFromConfig(cfg)
	}
	p := strings.Trim(prefix, "/")
	if p != "" {
		p += "/"
	}
	return &Store{
		client:            client,
		bucket:            bucket,
		prefix:            p,
		conditionalDelete: o.conditionalDelete,
		scanSize:          int32(o.scanSize),
	}
}

func (s *Store) objectKey(key string) string {
	return s.prefix + key
}

func (s *Store) lock(key string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	mu := &s.locks[h.Sum32()%storeLockStripes]
	mu.Lock()
	return mu.Unlock
}

// Scope implements objstore.Store.
func (s *Store) Scope() objstore.Scope {
	if s.conditionalDelete {
		return objstore.ScopeGlobal
	}
	return objstore.ScopeProcess
}

// Get implements objstore.Store.
func (s *Store) Get(ctx context.Context, key string) ([]byte, objstore.Version, error) {
	if err := objstore.ValidateKey(key); err != nil {
		return nil, "", err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(key)),
	})
	if err != nil {
		if isS3NotExist(err) {
			return nil, "", objstore.ErrNotExist
		}
		return nil, "", err
	}
	defer func() { _ = out.Body.Close() }()
	data, err := io.ReadAll(out.Body)
	if err != nil {
		return nil, "", err
	}
	return data, objstore.Version(aws.ToString(out.ETag)), nil
}

// Put implements objstore.Store.
func (s *Store) Put(ctx context.Context, key string, data []byte, opts objstore.PutOptions) (objstore.Version, error) {
	if err := objstore.ValidateKey(key); err != nil {
		return "", err
	}
	if opts.IfAbsent && opts.IfMatch != "" {
		return "", fmt.Errorf("%w: IfMatch and IfAbsent are mutually exclusive", objstore.ErrInvalidOptions)
	}
	if !s.conditionalDelete {
		defer s.lock(key)()
	}
	input := s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(key)),
		Body:   bytes.NewReader(data),
	}
	if opts.IfAbsent {
		input.IfNoneMatch = aws.String("*")
	}
	if opts.IfMatch != "" {
		input.IfMatch = aws.String(string(opts.IfMatch))
	}
	out, err := s.client.PutObject(ctx, &input)
	if err != nil {
		if isS3Conflict(err) || (opts.IfMatch != "" && isS3NotExist(err)) {
			return "", fmt.Errorf("%w: %w", objstore.ErrConflict, err)
		}
		return "", err
	}
	return objstore.Version(aws.ToString(out.ETag)), nil
}

// Delete implements objstore.Store.
func (s *Store) Delete(ctx context.Context, key string, ifMatch objstore.Version) error {
	if err := objstore.ValidateKey(key); err != nil {
		return err
	}
	if !s.conditionalDelete {
		defer s.lock(key)()
		return s.deleteUnconditionalLocked(ctx, key, ifMatch)
	}
	if ifMatch == "" {
		if _, err := s.head(ctx, key); err != nil {
			return err
		}
		_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
			Bucket: aws.String(s.bucket),
			Key:    aws.String(s.objectKey(key)),
		})
		if err != nil && isS3NotExist(err) {
			return objstore.ErrNotExist
		}
		return err
	}
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket:  aws.String(s.bucket),
		Key:     aws.String(s.objectKey(key)),
		IfMatch: aws.String(string(ifMatch)),
	})
	if err != nil {
		if isS3NotExist(err) {
			return objstore.ErrNotExist
		}
		if isS3Conflict(err) {
			return fmt.Errorf("%w: %w", objstore.ErrConflict, err)
		}
		return err
	}
	return nil
}

func (s *Store) deleteUnconditionalLocked(ctx context.Context, key string, ifMatch objstore.Version) error {
	ver, err := s.head(ctx, key)
	if err != nil {
		return err
	}
	if ifMatch != "" && ver != ifMatch {
		return objstore.ErrConflict
	}
	_, err = s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(key)),
	})
	if err != nil && isS3NotExist(err) {
		return objstore.ErrNotExist
	}
	return err
}

func (s *Store) head(ctx context.Context, key string) (objstore.Version, error) {
	head, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(key)),
	})
	if err != nil {
		if isS3NotExist(err) {
			return "", objstore.ErrNotExist
		}
		return "", err
	}
	return objstore.Version(aws.ToString(head.ETag)), nil
}

// Take implements objstore.Store.
func (s *Store) Take(ctx context.Context, key string) ([]byte, error) {
	if err := objstore.ValidateKey(key); err != nil {
		return nil, err
	}
	if !s.conditionalDelete {
		defer s.lock(key)()
		data, _, err := s.Get(ctx, key)
		if err != nil {
			return nil, err
		}
		if err := s.deleteUnconditionalLocked(ctx, key, ""); err != nil {
			return nil, err
		}
		return data, nil
	}
	for range maxTakeAttempts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, ver, err := s.Get(ctx, key)
		if err != nil {
			return nil, err
		}
		err = s.Delete(ctx, key, ver)
		if err == nil {
			return data, nil
		}
		if errors.Is(err, objstore.ErrNotExist) {
			return nil, objstore.ErrNotExist
		}
		if !errors.Is(err, objstore.ErrConflict) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("s3fs.Store.Take: exceeded %d attempts for %q: %w", maxTakeAttempts, key, objstore.ErrConflict)
}

// List implements objstore.Lister.
func (s *Store) List(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		fullPrefix := s.prefix + prefix
		var token *string
		for {
			if err := ctx.Err(); err != nil {
				yield("", err)
				return
			}
			out, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
				Bucket:            aws.String(s.bucket),
				Prefix:            aws.String(fullPrefix),
				MaxKeys:           aws.Int32(s.scanSize),
				ContinuationToken: token,
			})
			if err != nil {
				yield("", err)
				return
			}
			for _, obj := range out.Contents {
				k := strings.TrimPrefix(aws.ToString(obj.Key), s.prefix)
				if k == "" {
					continue
				}
				if !yield(k, nil) {
					return
				}
			}
			if !aws.ToBool(out.IsTruncated) {
				return
			}
			token = out.NextContinuationToken
		}
	}
}

func isS3NotExist(err error) bool {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchKey", "NoSuchBucket", "NotFound":
			return true
		}
	}
	var nsk *types.NoSuchKey
	var nsb *types.NoSuchBucket
	var nf *types.NotFound
	return errors.As(err, &nf) || errors.As(err, &nsk) || errors.As(err, &nsb)
}

func isS3Conflict(err error) bool {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "PreconditionFailed", "ConditionalRequestConflict":
			return true
		}
	}
	var respErr *smithyhttp.ResponseError
	if errors.As(err, &respErr) {
		code := respErr.HTTPStatusCode()
		return code == http.StatusPreconditionFailed || code == http.StatusConflict
	}
	return false
}
