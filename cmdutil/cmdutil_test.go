// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package cmdutil_test

import (
	"context"
	"path/filepath"
	"testing"

	"cloudeng.io/aws/awsconfig"
	"cloudeng.io/aws/awssecretsfs"
	"cloudeng.io/aws/cmdutil"
	"cloudeng.io/cmdutil/keys/keyscmd"
)

// isolateAWSEnv ensures that the AWS configuration is loaded without
// consulting the user's AWS configuration or credentials.
func isolateAWSEnv(t *testing.T) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(tmp, "nonexistent-aws-config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(tmp, "nonexistent-aws-creds"))
}

func TestNewKeychainFS(t *testing.T) {
	isolateAWSEnv(t)
	ctx := context.Background()
	ro, rw, err := cmdutil.NewKeychainFS(ctx, awsconfig.AWSConfig{AWSRegion: "us-west-2"})
	if err != nil {
		t.Fatalf("NewKeychainFS failed: %v", err)
	}
	if ro == nil || rw == nil {
		t.Fatalf("NewKeychainFS = (%v, %v), want non-nil filesystems", ro, rw)
	}
	if ro == rw {
		t.Fatal("expected distinct read-only and read/write filesystems")
	}
}

func TestWithKeychainFSAndPreHook(t *testing.T) {
	isolateAWSEnv(t)
	cfg := awsconfig.AWSConfig{AWSRegion: "us-west-2"}

	ctx, err := cmdutil.WithKeychainFS(context.Background(), cfg)
	if err != nil {
		t.Fatalf("WithKeychainFS failed: %v", err)
	}
	if _, ok := keyscmd.ReadOnlyKeychainFSFromContext(ctx); !ok {
		t.Fatal("expected read-only keychain FS in context")
	}
	if _, ok := keyscmd.ReadWriteKeychainFSFromContext(ctx); !ok {
		t.Fatal("expected read/write keychain FS in context")
	}

	for _, tc := range []struct{ id, want string }{
		{"", "withAWSKeychainFS"},
		{"custom", "custom"},
	} {
		hook := cmdutil.KeychainPreHook(tc.id, cfg)
		hCtx, id, post, err := hook(context.Background())
		if err != nil {
			t.Fatalf("KeychainPreHook failed: %v", err)
		}
		if id != tc.want {
			t.Errorf("hook id = %q, want %q", id, tc.want)
		}
		if post == nil {
			t.Fatal("expected non-nil postHook")
		}
		if pid, err := post(hCtx); err != nil || pid != tc.want {
			t.Errorf("postHook = (%q, %v), want (%q, nil)", pid, err, tc.want)
		}
		if _, ok := keyscmd.ReadWriteKeychainFSFromContext(hCtx); !ok {
			t.Fatal("expected read/write keychain FS from KeychainPreHook")
		}
	}
}

func TestKeychainFactory(t *testing.T) {
	isolateAWSEnv(t)
	ctx := context.Background()

	reg := keyscmd.DefaultKeychainRegistry()
	reg.Register(cmdutil.KeychainName, cmdutil.KeychainFactory)

	fs, err := keyscmd.NewKeychainFromRegistry(ctx, reg, cmdutil.KeychainName,
		awsconfig.AWSConfig{AWSRegion: "us-west-2"},
		awssecretsfs.WithAllowCreation(true))
	if err != nil {
		t.Fatalf("NewKeychainFromRegistry failed: %v", err)
	}
	if _, ok := fs.(*awssecretsfs.T); !ok {
		t.Fatalf("got %T, want *awssecretsfs.T", fs)
	}

	// No configuration supplied: AWS is enabled with defaults.
	t.Setenv("AWS_REGION", "us-east-1")
	if _, err := cmdutil.KeychainFactory(ctx); err != nil {
		t.Fatalf("KeychainFactory with no args failed: %v", err)
	}
}
