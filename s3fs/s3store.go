// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package s3fs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strings"

	"cloudeng.io/aws/internal/storelock"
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
	maxTakeAttempts = 64
	maxScanSize     = 1000 // the most keys that S3 returns per listing.
)

// wrapErr adds the operation and key to err, preserving it for errors.Is/As.
func wrapErr(op, key string, err error) error {
	return fmt.Errorf("s3fs.Store.%s %q: %w", op, key, err)
}

// Store is an objstore.Store and objstore.Lister backed by an S3 bucket and
// optional key prefix. Conditional writes use S3's PutObject If-Match /
// If-None-Match against the object's ETag. When conditional deletes are
// enabled (the default), Take uses DeleteObject with If-Match and Store
// reports objstore.ScopeGlobal; otherwise mutations are serialized in-process
// and Store reports objstore.ScopeProcess, unless WithStoreLocker is used in
// which case a distributed lock is also held and Store reports
// objstore.ScopeGlobal if every client uses the same Locker.
type Store struct {
	client            Client
	bucket            string
	prefix            string
	conditionalDelete bool
	scanSize          int32
	locks             *storelock.T
}

// NewStore creates a new Store backed by bucket and prefix in S3.
// If prefix is non-empty, a trailing '/' is ensured so keys are stored below
// prefix. cfg is not used if WithS3Client is specified, and WithScanSize is
// clamped to the range 1 to 1000.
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
		scanSize:          int32(min(max(o.scanSize, 1), maxScanSize)), //nolint:gosec // G115: clamped.
		locks:             storelock.New(o.locker),
	}
}

func (s *Store) objectKey(key string) string {
	return s.prefix + key
}

// lockName is the name of the lock for key, qualified by the bucket so that
// a Locker may be shared by stores for different buckets.
func (s *Store) lockName(key string) string {
	return s.bucket + "/" + s.objectKey(key)
}

// Scope implements objstore.Store.
func (s *Store) Scope() objstore.Scope {
	if s.conditionalDelete || s.locks.Distributed() {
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
		return nil, "", wrapErr("Get", key, err)
	}
	defer func() { _ = out.Body.Close() }()
	data, err := io.ReadAll(out.Body)
	if err != nil {
		return nil, "", wrapErr("Get", key, err)
	}
	return data, objstore.Version(aws.ToString(out.ETag)), nil
}

// Put implements objstore.Store.
func (s *Store) Put(ctx context.Context, key string, data []byte, opts objstore.PutOptions) (ver objstore.Version, err error) {
	if err := objstore.ValidateKey(key); err != nil {
		return "", err
	}
	if opts.IfAbsent && opts.IfMatch != "" {
		return "", fmt.Errorf("%w: IfMatch and IfAbsent are mutually exclusive", objstore.ErrInvalidOptions)
	}
	if !s.conditionalDelete {
		release, lerr := s.locks.Lock(ctx, s.lockName(key))
		if lerr != nil {
			return "", lerr
		}
		defer release(&err)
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
		return "", wrapErr("Put", key, err)
	}
	return objstore.Version(aws.ToString(out.ETag)), nil
}

// Delete implements objstore.Store. Without ifMatch the existence check and
// the delete are separate requests, so a concurrent Delete may be reported as
// a success.
func (s *Store) Delete(ctx context.Context, key string, ifMatch objstore.Version) (err error) {
	if err := objstore.ValidateKey(key); err != nil {
		return err
	}
	if !s.conditionalDelete {
		release, lerr := s.locks.Lock(ctx, s.lockName(key))
		if lerr != nil {
			return lerr
		}
		defer release(&err)
		return s.deleteUnconditionalLocked(ctx, key, ifMatch)
	}
	input := s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(key)),
	}
	if ifMatch == "" {
		if _, err := s.head(ctx, key); err != nil {
			return err
		}
	} else {
		input.IfMatch = aws.String(string(ifMatch))
	}
	if _, err := s.client.DeleteObject(ctx, &input); err != nil {
		switch {
		case isS3NotExist(err):
			return objstore.ErrNotExist
		case ifMatch != "" && isS3Conflict(err):
			return fmt.Errorf("%w: %w", objstore.ErrConflict, err)
		}
		return wrapErr("Delete", key, err)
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
	if err != nil {
		if isS3NotExist(err) {
			return objstore.ErrNotExist
		}
		return wrapErr("Delete", key, err)
	}
	return nil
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
		return "", wrapErr("Head", key, err)
	}
	return objstore.Version(aws.ToString(head.ETag)), nil
}

// Take implements objstore.Store.
func (s *Store) Take(ctx context.Context, key string) (taken []byte, err error) {
	if err := objstore.ValidateKey(key); err != nil {
		return nil, err
	}
	if !s.conditionalDelete {
		release, lerr := s.locks.Lock(ctx, s.lockName(key))
		if lerr != nil {
			return nil, lerr
		}
		defer release(&err)
		data, _, gerr := s.Get(ctx, key)
		if gerr != nil {
			return nil, gerr
		}
		if derr := s.deleteUnconditionalLocked(ctx, key, ""); derr != nil {
			return nil, derr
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
		if !errors.Is(err, objstore.ErrConflict) {
			return nil, err // includes ErrNotExist.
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
				yield("", wrapErr("List", prefix, err))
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
