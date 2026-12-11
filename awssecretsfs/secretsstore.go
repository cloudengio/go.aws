// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package awssecretsfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"strings"

	"cloudeng.io/aws/internal/storelock"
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
	secretPayloadVersion = byte(1)

	// maxSecretBinary is the largest SecretBinary that Secrets Manager accepts.
	maxSecretBinary = 65536
)

// ErrSecretTooLarge is returned by Store.Put when the data, with the
// store's one byte encoding header, exceeds the Secrets Manager limit.
var ErrSecretTooLarge = errors.New("secret exceeds the 65536 byte Secrets Manager limit")

// validSecretName reports whether name uses only the characters that
// Secrets Manager allows in secret names.
func validSecretName(name string) bool {
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("/_+=.@-", r):
		default:
			return false
		}
	}
	return true
}

// Store is an objstore.Store and objstore.Lister backed by AWS Secrets
// Manager. Because Secrets Manager does not support native compare-and-swap
// across independent operations, Store serializes operations per key using
// in-process locks and derives versions from object contents. It reports
// objstore.ScopeProcess unless WithStoreLocker is used, in which case it
// also takes a distributed lock for each mutation and reports
// objstore.ScopeGlobal, provided that every client of the secrets uses a
// Store with the same locking. Keys, and the prefix, may only contain the
// characters that Secrets Manager allows in names (letters, digits and
// "/_+=.@-"), and values are limited to 65535 bytes.
type Store struct {
	client              Client
	prefix              string
	recoveryDelayInDays int64
	locks               *storelock.T
}

// NewStore creates a new Store backed by AWS Secrets Manager. If prefix is
// non-empty, keys are stored under "<prefix>/<key>". By default, Store sets
// the deletion recovery window to 0 (immediate deletion without recovery) so
// Delete and Take take effect immediately; use WithRecoveryDelay to override,
// in which case a Put to a key that is awaiting deletion restores it first.
// cfg is not used if WithSecretsClient is specified.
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
		locks:               storelock.New(o.locker),
	}
}

func (s *Store) secretName(key string) string {
	return s.prefix + key
}

// validate checks key and that it forms a valid secret name.
func (s *Store) validate(key string) error {
	if err := objstore.ValidateKey(key); err != nil {
		return err
	}
	if !validSecretName(s.secretName(key)) {
		return fmt.Errorf("%w: %q contains characters not allowed in secret names", objstore.ErrInvalidKey, s.secretName(key))
	}
	return nil
}

// secretState is the state of a secret as seen by getLocked.
type secretState int

const (
	secretAbsent    secretState = iota
	secretPresent               // exists and is readable.
	secretScheduled             // exists but is awaiting deletion.
)

// isScheduledForDeletion reports whether err is Secrets Manager's response
// to an operation on a secret that is awaiting deletion.
func isScheduledForDeletion(err error) bool {
	ire, ok := errors.AsType[*types.InvalidRequestException](err)
	if !ok {
		return false
	}
	msg := ire.ErrorMessage()
	return strings.Contains(msg, "marked for deletion") || strings.Contains(msg, "currently marked deleted")
}

// Scope implements objstore.Store.
func (s *Store) Scope() objstore.Scope {
	if s.locks.Distributed() {
		return objstore.ScopeGlobal
	}
	return objstore.ScopeProcess
}

func (s *Store) getLocked(ctx context.Context, key string) ([]byte, objstore.Version, secretState, error) {
	out, err := s.client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{
		SecretId: aws.String(s.secretName(key)),
	})
	if err != nil {
		if isScheduledForDeletion(err) {
			return nil, "", secretScheduled, nil
		}
		if err = translateError(err); errors.Is(err, fs.ErrNotExist) {
			return nil, "", secretAbsent, nil
		}
		return nil, "", secretAbsent, err
	}
	raw := getData(out)
	if len(raw) == 0 || raw[0] != secretPayloadVersion {
		return nil, "", secretAbsent, fmt.Errorf("awssecretsfs.Store: unexpected secret encoding for %q", key)
	}
	data := bytes.Clone(raw[1:])
	return data, objstore.ContentVersion(data), secretPresent, nil
}

// Get implements objstore.Store.
func (s *Store) Get(ctx context.Context, key string) ([]byte, objstore.Version, error) {
	if err := s.validate(key); err != nil {
		return nil, "", err
	}
	// GetSecretValue is a single, atomic, request so no lock is needed.
	data, ver, state, err := s.getLocked(ctx, key)
	if err != nil {
		return nil, "", err
	}
	if state != secretPresent {
		return nil, "", objstore.ErrNotExist
	}
	return data, ver, nil
}

// Put implements objstore.Store.
func (s *Store) Put(ctx context.Context, key string, data []byte, opts objstore.PutOptions) (ver objstore.Version, err error) {
	if err := s.validate(key); err != nil {
		return "", err
	}
	if len(data)+1 > maxSecretBinary {
		return "", fmt.Errorf("%w: %q is %v bytes", ErrSecretTooLarge, key, len(data))
	}
	release, err := s.locks.Lock(ctx, s.secretName(key))
	if err != nil {
		return "", err
	}
	defer release(&err)
	_, cur, state, err := s.getLocked(ctx, key)
	if err != nil {
		return "", err
	}
	if err := opts.Check(state == secretPresent, cur); err != nil {
		return "", err
	}
	payload := make([]byte, 1+len(data))
	payload[0] = secretPayloadVersion
	copy(payload[1:], data)
	name := aws.String(s.secretName(key))
	switch state {
	case secretAbsent:
		_, err = s.client.CreateSecret(ctx, &secretsmanager.CreateSecretInput{
			Name:         name,
			SecretBinary: payload,
		})
	case secretScheduled:
		// A secret awaiting deletion can neither be written nor re-created.
		if _, err = s.client.RestoreSecret(ctx, &secretsmanager.RestoreSecretInput{SecretId: name}); err != nil {
			return "", translateError(err)
		}
		fallthrough
	case secretPresent:
		_, err = s.client.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{
			SecretId:     name,
			SecretBinary: payload,
		})
	}
	if err != nil {
		return "", translateError(err)
	}
	return objstore.ContentVersion(data), nil
}

// Delete implements objstore.Store.
func (s *Store) Delete(ctx context.Context, key string, ifMatch objstore.Version) (err error) {
	if err := s.validate(key); err != nil {
		return err
	}
	release, err := s.locks.Lock(ctx, s.secretName(key))
	if err != nil {
		return err
	}
	defer release(&err)
	_, cur, state, err := s.getLocked(ctx, key)
	if err != nil {
		return err
	}
	if state != secretPresent {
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
func (s *Store) Take(ctx context.Context, key string) (data []byte, err error) {
	if err := s.validate(key); err != nil {
		return nil, err
	}
	release, err := s.locks.Lock(ctx, s.secretName(key))
	if err != nil {
		return nil, err
	}
	defer release(&err)
	data, _, state, err := s.getLocked(ctx, key)
	if err != nil {
		return nil, err
	}
	if state != secretPresent {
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
