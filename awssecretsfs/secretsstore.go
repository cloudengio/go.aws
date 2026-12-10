// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package awssecretsfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"iter"
	"strings"
	"sync"

	"cloudeng.io/file/objstore"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
)

var (
	_ objstore.Store  = (*Store)(nil)
	_ objstore.Lister = (*Store)(nil)
)

const (
	storeLockStripes     = 64
	secretPayloadVersion = byte(1)
)

// Store is an objstore.Store and objstore.Lister backed by AWS Secrets
// Manager. Because Secrets Manager does not support native compare-and-swap
// across independent operations, Store serializes operations per key using
// in-process lock stripes, derives versions from object contents, and reports
// objstore.ScopeProcess.
type Store struct {
	client              Client
	prefix              string
	recoveryDelayInDays int64
	locks               [storeLockStripes]sync.Mutex
}

// NewStore creates a new Store backed by AWS Secrets Manager. If prefix is
// non-empty, keys are stored under "<prefix>/<key>". By default, Store sets
// the deletion recovery window to 0 (immediate deletion without recovery) so
// Delete and Take take effect immediately; use WithRecoveryDelay to override.
func NewStore(cfg aws.Config, prefix string, opts ...Option) *Store {
	o := options{
		recoveryDelayInDays: 0,
	}
	for _, fn := range opts {
		fn(&o)
	}
	client := o.client
	if client == nil {
		client = secretsmanager.NewFromConfig(cfg)
	}
	p := strings.Trim(prefix, "/")
	if p != "" {
		p += "/"
	}
	return &Store{
		client:              client,
		prefix:              p,
		recoveryDelayInDays: o.recoveryDelayInDays,
	}
}

func (s *Store) secretName(key string) string {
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
	return objstore.ScopeProcess
}

func (s *Store) getLocked(ctx context.Context, key string) ([]byte, objstore.Version, bool, error) {
	out, err := s.client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{
		SecretId: aws.String(s.secretName(key)),
	})
	if err != nil {
		err = translateError(err)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, "", false, nil
		}
		if ire, ok := errors.AsType[*types.InvalidRequestException](err); ok {
			if strings.Contains(ire.ErrorMessage(), "marked for deletion") {
				return nil, "", false, nil
			}
		}
		return nil, "", false, err
	}
	raw := getData(out)
	if len(raw) == 0 || raw[0] != secretPayloadVersion {
		return nil, "", false, fmt.Errorf("awssecretsfs.Store: unexpected secret encoding for %q", key)
	}
	data := bytes.Clone(raw[1:])
	return data, objstore.ContentVersion(data), true, nil
}

// Get implements objstore.Store.
func (s *Store) Get(ctx context.Context, key string) ([]byte, objstore.Version, error) {
	if err := objstore.ValidateKey(key); err != nil {
		return nil, "", err
	}
	defer s.lock(key)()
	data, ver, ok, err := s.getLocked(ctx, key)
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, "", objstore.ErrNotExist
	}
	return data, ver, nil
}

// Put implements objstore.Store.
func (s *Store) Put(ctx context.Context, key string, data []byte, opts objstore.PutOptions) (objstore.Version, error) {
	if err := objstore.ValidateKey(key); err != nil {
		return "", err
	}
	defer s.lock(key)()
	_, cur, ok, err := s.getLocked(ctx, key)
	if err != nil {
		return "", err
	}
	if err := opts.Check(ok, cur); err != nil {
		return "", err
	}
	payload := make([]byte, 1+len(data))
	payload[0] = secretPayloadVersion
	copy(payload[1:], data)
	if ok {
		_, err = s.client.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{
			SecretId:     aws.String(s.secretName(key)),
			SecretBinary: payload,
		})
	} else {
		_, err = s.client.CreateSecret(ctx, &secretsmanager.CreateSecretInput{
			Name:         aws.String(s.secretName(key)),
			SecretBinary: payload,
		})
	}
	if err != nil {
		return "", translateError(err)
	}
	return objstore.ContentVersion(data), nil
}

// Delete implements objstore.Store.
func (s *Store) Delete(ctx context.Context, key string, ifMatch objstore.Version) error {
	if err := objstore.ValidateKey(key); err != nil {
		return err
	}
	defer s.lock(key)()
	_, cur, ok, err := s.getLocked(ctx, key)
	if err != nil {
		return err
	}
	if !ok {
		return objstore.ErrNotExist
	}
	if ifMatch != "" && cur != ifMatch {
		return objstore.ErrConflict
	}
	return s.deleteLocked(ctx, key)
}

func (s *Store) deleteLocked(ctx context.Context, key string) error {
	in := &secretsmanager.DeleteSecretInput{
		SecretId: aws.String(s.secretName(key)),
	}
	if s.recoveryDelayInDays == 0 {
		in.ForceDeleteWithoutRecovery = aws.Bool(true)
	} else {
		in.RecoveryWindowInDays = aws.Int64(s.recoveryDelayInDays)
	}
	_, err := s.client.DeleteSecret(ctx, in)
	return translateError(err)
}

// Take implements objstore.Store.
func (s *Store) Take(ctx context.Context, key string) ([]byte, error) {
	if err := objstore.ValidateKey(key); err != nil {
		return nil, err
	}
	defer s.lock(key)()
	data, _, ok, err := s.getLocked(ctx, key)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, objstore.ErrNotExist
	}
	if err := s.deleteLocked(ctx, key); err != nil {
		return nil, err
	}
	return data, nil
}

// List implements objstore.Lister.
func (s *Store) List(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		fullPrefix := s.prefix + prefix
		var filters []types.Filter
		if fullPrefix != "" {
			filters = []types.Filter{{
				Key:    types.FilterNameStringTypeName,
				Values: []string{fullPrefix},
			}}
		}
		var nextToken *string
		for {
			if err := ctx.Err(); err != nil {
				yield("", err)
				return
			}
			out, err := s.client.ListSecrets(ctx, &secretsmanager.ListSecretsInput{
				Filters:   filters,
				NextToken: nextToken,
			})
			if err != nil {
				yield("", translateError(err))
				return
			}
			if !s.yieldSecrets(out.SecretList, fullPrefix, yield) || out.NextToken == nil {
				return
			}
			nextToken = out.NextToken
		}
	}
}

func (s *Store) yieldSecrets(entries []types.SecretListEntry, fullPrefix string, yield func(string, error) bool) bool {
	for _, entry := range entries {
		if entry.DeletedDate != nil {
			continue
		}
		name := aws.ToString(entry.Name)
		if !strings.HasPrefix(name, fullPrefix) {
			continue
		}
		if k := strings.TrimPrefix(name, s.prefix); k != "" && !yield(k, nil) {
			return false
		}
	}
	return true
}
