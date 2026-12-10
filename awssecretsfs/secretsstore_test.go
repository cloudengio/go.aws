// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package awssecretsfs_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"cloudeng.io/aws/awssecretsfs"
	"cloudeng.io/aws/awstestutil"
	"cloudeng.io/file/objstore"
	"cloudeng.io/file/objstore/objstoretest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
)

type mockSecretsClient struct {
	mu      sync.Mutex
	secrets map[string][]byte
}

func newMockSecretsClient() *mockSecretsClient {
	return &mockSecretsClient{secrets: make(map[string][]byte)}
}

func (m *mockSecretsClient) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.secrets[aws.ToString(in.SecretId)]
	if !ok {
		return nil, &types.ResourceNotFoundException{Message: aws.String("not found")}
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
	delete(m.secrets, name)
	return &secretsmanager.DeleteSecretOutput{Name: aws.String(name)}, nil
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
		if strings.HasPrefix(k, prefix) {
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
