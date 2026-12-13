// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package awssecretsfs_test

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"cloudeng.io/aws/awssecretsfs"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
)

// raceClient reports that a secret does not exist and then, as happens when
// another process creates it in between, that it already does.
type raceClient struct {
	mockClient
}

func (*raceClient) DescribeSecret(context.Context, *secretsmanager.DescribeSecretInput, ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error) {
	return nil, &types.ResourceNotFoundException{}
}

func (*raceClient) CreateSecret(context.Context, *secretsmanager.CreateSecretInput, ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error) {
	return nil, &types.ResourceExistsException{}
}

func TestWriteFileLosesCreationRace(t *testing.T) {
	sfs := awssecretsfs.New(aws.Config{}, awssecretsfs.WithSecretsClient(&raceClient{}), awssecretsfs.WithAllowCreation(true))
	err := sfs.WriteFileCtx(t.Context(), "name", []byte("v"), 0600)
	if !errors.Is(err, fs.ErrExist) {
		t.Errorf("got %v, want an error wrapping fs.ErrExist", err)
	}
}
