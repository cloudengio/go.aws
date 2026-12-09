// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

// Package cmdutil provides helpers for command-line tools that use AWS,
// including a keychain factory and pre-hook helpers for creating and storing
// read-only and read/write AWS Secrets Manager backed keychain filesystems
// in a context. The keychain filesystems are stored using
// cloudeng.io/cmdutil/keys/keyscmd so that they are accessible to commands
// that are agnostic of the keychain backend.
package cmdutil

import (
	"context"

	"cloudeng.io/aws/awsconfig"
	"cloudeng.io/aws/awssecretsfs"
	"cloudeng.io/cmdutil/keys/keyscmd"
	"cloudeng.io/cmdutil/registry"
	"cloudeng.io/cmdutil/subcmd"
	"cloudeng.io/file"
	"github.com/aws/aws-sdk-go-v2/aws"
)

// KeychainName is the name under which KeychainFactory is conventionally
// registered in a keyscmd.KeychainRegistry.
const KeychainName = "aws-secrets"

// loadConfig loads the AWS configuration for cfg; AWS is always enabled
// since the caller has explicitly requested an AWS backed keychain.
func loadConfig(ctx context.Context, cfg awsconfig.AWSConfig) (aws.Config, error) {
	cfg.AWS = true
	return cfg.Load(ctx)
}

// NewKeychainFS loads the AWS configuration specified by cfg once and
// returns read-only and read/write AWS Secrets Manager filesystems that
// share it. The read/write filesystem allows secrets to be created and
// updated; additional options are applied to both filesystems.
func NewKeychainFS(ctx context.Context, cfg awsconfig.AWSConfig, opts ...awssecretsfs.Option) (ro, rw *awssecretsfs.T, err error) {
	awscfg, err := loadConfig(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	rwOpts := make([]awssecretsfs.Option, 0, len(opts)+2)
	rwOpts = append(rwOpts, opts...)
	rwOpts = append(rwOpts,
		awssecretsfs.WithAllowCreation(true),
		awssecretsfs.WithAllowUpdates(true))
	return awssecretsfs.New(awscfg, opts...), awssecretsfs.New(awscfg, rwOpts...), nil
}

// WithKeychainFS creates both a read-only and a read/write AWS Secrets
// Manager keychain filesystem from cfg and stores them in ctx, accessible
// via keyscmd.ReadOnlyKeychainFSFromContext and
// keyscmd.ReadWriteKeychainFSFromContext.
func WithKeychainFS(ctx context.Context, cfg awsconfig.AWSConfig, opts ...awssecretsfs.Option) (context.Context, error) {
	ro, rw, err := NewKeychainFS(ctx, cfg, opts...)
	if err != nil {
		return ctx, err
	}
	return keyscmd.ContextWithKeychainFS(ctx, ro, rw), nil
}

// KeychainPreHook returns a subcmd.PreHook that calls WithKeychainFS with cfg.
func KeychainPreHook(id string, cfg awsconfig.AWSConfig, opts ...awssecretsfs.Option) subcmd.PreHook {
	if id == "" {
		id = "withAWSKeychainFS"
	}
	return func(ctx context.Context) (context.Context, string, subcmd.PostHook, error) {
		postHook := func(context.Context) (string, error) { return id, nil }
		ctx, err := WithKeychainFS(ctx, cfg, opts...)
		return ctx, id, postHook, err
	}
}

// KeychainFactory is a keyscmd.KeychainFactory that creates an AWS Secrets
// Manager backed keychain. args may contain an awsconfig.AWSConfig (the
// first one is used, the zero value otherwise) and any number of
// awssecretsfs.Option values. AWS is always enabled for the loaded
// configuration.
func KeychainFactory(ctx context.Context, args ...any) (file.ReadWriteFileFS, error) {
	var cfg awsconfig.AWSConfig
	if cfgs := registry.ConvertAnyArgs[awsconfig.AWSConfig](args...); len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	awscfg, err := loadConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return awssecretsfs.New(awscfg, registry.ConvertAnyArgs[awssecretsfs.Option](args...)...), nil
}

var _ keyscmd.KeychainFactory = KeychainFactory
