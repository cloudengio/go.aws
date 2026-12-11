// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package awssecretsfs_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloudeng.io/aws/awssecretsfs"
	"cloudeng.io/aws/awstestutil"
	"cloudeng.io/file/objstore"
	"cloudeng.io/file/objstore/objstoretest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
)

type mockSecretsClient struct {
	mu        sync.Mutex
	secrets   map[string][]byte
	scheduled map[string]bool // secrets awaiting deletion.
}

func newMockSecretsClient() *mockSecretsClient {
	return &mockSecretsClient{secrets: make(map[string][]byte), scheduled: make(map[string]bool)}
}

func markedForDeletion() error {
	return &types.InvalidRequestException{Message: aws.String("You can't perform this operation on the secret because it was marked for deletion.")}
}

func (m *mockSecretsClient) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.secrets[aws.ToString(in.SecretId)]
	if !ok {
		return nil, &types.ResourceNotFoundException{Message: aws.String("not found")}
	}
	if m.scheduled[aws.ToString(in.SecretId)] {
		return nil, markedForDeletion()
	}
	return &secretsmanager.GetSecretValueOutput{
		Name:         in.SecretId,
		SecretBinary: bytes.Clone(data),
	}, nil
}

func (m *mockSecretsClient) CreateSecret(_ context.Context, in *secretsmanager.CreateSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	name := aws.ToString(in.Name)
	if m.scheduled[name] {
		return nil, markedForDeletion()
	}
	if _, ok := m.secrets[name]; ok {
		return nil, &types.ResourceExistsException{Message: aws.String("already exists")}
	}
	data := in.SecretBinary
	if data == nil && in.SecretString != nil {
		data = []byte(*in.SecretString)
	}
	m.secrets[name] = bytes.Clone(data)
	return &secretsmanager.CreateSecretOutput{Name: aws.String(name)}, nil
}

func (m *mockSecretsClient) PutSecretValue(_ context.Context, in *secretsmanager.PutSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	name := aws.ToString(in.SecretId)
	if _, ok := m.secrets[name]; !ok {
		return nil, &types.ResourceNotFoundException{Message: aws.String("not found")}
	}
	if m.scheduled[name] {
		return nil, markedForDeletion()
	}
	data := in.SecretBinary
	if data == nil && in.SecretString != nil {
		data = []byte(*in.SecretString)
	}
	m.secrets[name] = bytes.Clone(data)
	return &secretsmanager.PutSecretValueOutput{Name: aws.String(name)}, nil
}

func (m *mockSecretsClient) DeleteSecret(_ context.Context, in *secretsmanager.DeleteSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.DeleteSecretOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	name := aws.ToString(in.SecretId)
	if _, ok := m.secrets[name]; !ok {
		return nil, &types.ResourceNotFoundException{Message: aws.String("not found")}
	}
	if aws.ToBool(in.ForceDeleteWithoutRecovery) {
		delete(m.secrets, name)
	} else {
		m.scheduled[name] = true
	}
	return &secretsmanager.DeleteSecretOutput{Name: aws.String(name)}, nil
}

func (m *mockSecretsClient) RestoreSecret(_ context.Context, in *secretsmanager.RestoreSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.RestoreSecretOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	name := aws.ToString(in.SecretId)
	if _, ok := m.secrets[name]; !ok {
		return nil, &types.ResourceNotFoundException{Message: aws.String("not found")}
	}
	delete(m.scheduled, name)
	return &secretsmanager.RestoreSecretOutput{Name: aws.String(name)}, nil
}

func (m *mockSecretsClient) ListSecrets(_ context.Context, in *secretsmanager.ListSecretsInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.ListSecretsOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var prefix string
	for _, f := range in.Filters {
		if f.Key == types.FilterNameStringTypeName && len(f.Values) > 0 {
			prefix = f.Values[0]
		}
	}
	var names []string
	for k := range m.secrets {
		if strings.HasPrefix(k, prefix) && !m.scheduled[k] {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	var list []types.SecretListEntry
	for _, n := range names {
		list = append(list, types.SecretListEntry{Name: aws.String(n)})
	}
	return &secretsmanager.ListSecretsOutput{SecretList: list}, nil
}

func (m *mockSecretsClient) DescribeSecret(_ context.Context, _ *secretsmanager.DescribeSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error) {
	panic("not implemented")
}

func (m *mockSecretsClient) ListSecretVersionIds(_ context.Context, _ *secretsmanager.ListSecretVersionIdsInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.ListSecretVersionIdsOutput, error) { //nolint:revive
	panic("not implemented")
}

func TestStore(t *testing.T) {
	var seq atomic.Int64
	newStore := func(t *testing.T) objstore.Store {
		t.Helper()
		prefix := fmt.Sprintf("objstore-test-%d", seq.Add(1))
		return awssecretsfs.NewStore(aws.Config{}, prefix, awssecretsfs.WithSecretsClient(newMockSecretsClient()))
	}
	s := newStore(t)
	if got, want := s.Scope(), objstore.ScopeProcess; got != want {
		t.Fatalf("Scope() = %v, want %v", got, want)
	}
	objstoretest.Run(t, newStore)
}

func TestStoreRecoveryDelay(t *testing.T) {
	ctx := t.Context()
	client := newMockSecretsClient()
	s := awssecretsfs.NewStore(aws.Config{}, "p", awssecretsfs.WithSecretsClient(client), awssecretsfs.WithRecoveryDelay(7))
	if _, err := s.Put(ctx, "k", []byte("one"), objstore.PutOptions{IfAbsent: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "k", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(ctx, "k"); !errors.Is(err, objstore.ErrNotExist) {
		t.Fatalf("got %v, want ErrNotExist", err)
	}
	if err := s.Delete(ctx, "k", ""); !errors.Is(err, objstore.ErrNotExist) {
		t.Fatalf("got %v, want ErrNotExist", err)
	}
	if _, err := s.Put(ctx, "k", []byte("two"), objstore.PutOptions{IfMatch: "x"}); err == nil {
		t.Fatal("expected an error for IfMatch on a deleted key")
	}
	if _, err := s.Put(ctx, "k", []byte("two"), objstore.PutOptions{IfAbsent: true}); err != nil {
		t.Fatalf("Put after Delete: %v", err)
	}
	got, _, err := s.Get(ctx, "k")
	if err != nil || string(got) != "two" {
		t.Fatalf("got %q, %v, want two", got, err)
	}
	// Take followed by a Put must work in the same way.
	if _, err := s.Take(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "k", []byte("three"), objstore.PutOptions{IfAbsent: true}); err != nil {
		t.Fatalf("Put after Take: %v", err)
	}
}

func TestStoreValidation(t *testing.T) {
	ctx := t.Context()
	s := awssecretsfs.NewStore(aws.Config{}, "p", awssecretsfs.WithSecretsClient(newMockSecretsClient()))
	for _, key := range []string{"a b", "a:b", "ü"} {
		if _, err := s.Put(ctx, key, nil, objstore.PutOptions{}); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Put(%q): got %v, want ErrInvalidKey", key, err)
		}
		if _, _, err := s.Get(ctx, key); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Get(%q): got %v, want ErrInvalidKey", key, err)
		}
	}
	if _, err := s.Put(ctx, "ok/a_b-c.d@e=f+g", []byte("x"), objstore.PutOptions{}); err != nil {
		t.Errorf("valid key: %v", err)
	}
	if _, err := s.Put(ctx, "big", make([]byte, 65536), objstore.PutOptions{}); !errors.Is(err, awssecretsfs.ErrSecretTooLarge) {
		t.Errorf("got %v, want ErrSecretTooLarge", err)
	}
	if _, err := s.Put(ctx, "big", make([]byte, 65535), objstore.PutOptions{}); err != nil {
		t.Errorf("largest value: %v", err)
	}
}

func TestStoreContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s := awssecretsfs.NewStore(aws.Config{}, "p", awssecretsfs.WithSecretsClient(newMockSecretsClient()))
	if _, err := s.Put(ctx, "k", nil, objstore.PutOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want Canceled", err)
	}
}

func fastLocker(l objstore.Store) objstore.Locker {
	return objstore.NewLeaseLocker(l, "locks/", time.Minute, objstore.WithLeasePollInterval(2*time.Millisecond))
}

// TestStoreDistributedLocker uses two Stores, with separate in-process locks
// as if in two processes, that share only the client and a Locker.
func TestStoreDistributedLocker(t *testing.T) {
	ctx := t.Context()
	client := newMockSecretsClient()
	locker := fastLocker(objstore.NewMemory())
	newStore := func() *awssecretsfs.Store {
		return awssecretsfs.NewStore(aws.Config{}, "p", awssecretsfs.WithSecretsClient(client), awssecretsfs.WithStoreLocker(locker))
	}
	a, b := newStore(), newStore()
	if got, want := a.Scope(), objstore.ScopeGlobal; got != want {
		t.Fatalf("Scope() = %v, want %v", got, want)
	}
	for round := range 10 {
		key := fmt.Sprintf("k%d", round)
		if _, err := a.Put(ctx, key, []byte("v"), objstore.PutOptions{IfAbsent: true}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var taken atomic.Int64
		for i := range 8 {
			wg.Add(1)
			s := []*awssecretsfs.Store{a, b}[i%2]
			go func() {
				defer wg.Done()
				if _, err := s.Take(ctx, key); err == nil {
					taken.Add(1)
				} else if !errors.Is(err, objstore.ErrNotExist) {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if got := taken.Load(); got != 1 {
			t.Fatalf("round %v: %v Takes succeeded, want 1", round, got)
		}
	}
}

type failingUnlock struct {
	objstore.Locker
	err error
}

func (f failingUnlock) Lock(ctx context.Context, key string) (func(context.Context) error, error) {
	unlock, err := f.Locker.Lock(ctx, key)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		_ = unlock(ctx)
		return f.err
	}, nil
}

func TestStoreLockerUnlockError(t *testing.T) {
	lost := errors.New("lease lost")
	locker := failingUnlock{Locker: fastLocker(objstore.NewMemory()), err: lost}
	s := awssecretsfs.NewStore(aws.Config{}, "p",
		awssecretsfs.WithSecretsClient(newMockSecretsClient()), awssecretsfs.WithStoreLocker(locker))
	if _, err := s.Put(t.Context(), "k", []byte("v"), objstore.PutOptions{}); !errors.Is(err, lost) {
		t.Errorf("got %v, want %v", err, lost)
	}
	// An operation's own error takes precedence.
	if err := s.Delete(t.Context(), "missing", ""); !errors.Is(err, objstore.ErrNotExist) {
		t.Errorf("got %v, want ErrNotExist", err)
	}
}

func TestStoreLocalstack(t *testing.T) {
	awstestutil.SkipAWSTests(t)
	cfg := awstestutil.DefaultAWSConfig()
	client := awsInstance.SecretsManager(cfg)

	var seq atomic.Int64
	newStore := func(t *testing.T) objstore.Store {
		t.Helper()
		prefix := fmt.Sprintf("objstore-ls-%d", seq.Add(1))
		return awssecretsfs.NewStore(cfg, prefix, awssecretsfs.WithSecretsClient(client))
	}
	objstoretest.Run(t, newStore)
}
