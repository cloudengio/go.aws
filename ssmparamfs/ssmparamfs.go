// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

// Package ssmparamfs provides a read-only implementation of file.FS and
// file.ReadFileFS backed by the AWS Systems Manager Parameter Store. Each
// parameter is treated as a file whose contents are the parameter's value.
//
// Names may be given either as parameter names, eg. "/app/config.yml", or
// as URIs with the "ssm" scheme, eg. "ssm:///app/config.yml", in which case
// the "ssm://" prefix is removed to obtain the parameter name. Hierarchical
// parameter names start with a "/", so the URI form has three slashes.
//
// The FS is intended for reading configuration files, for example via
// cloudeng.io/cmdutil/cmdconfig with Spec.FS set to an instance of T and
// Spec.Dirs set to an "ssm://" prefix. Directories are not supported:
// Stat reports every parameter as a regular file and a name that is not a
// parameter as not existing.
package ssmparamfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"time"

	"cloudeng.io/file"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"
)

// Scheme is the URI scheme used for Parameter Store names.
const Scheme = "ssm"

const schemePrefix = Scheme + "://"

// Client represents the set of Parameter Store methods used by ssmparamfs.
type Client interface {
	GetParameter(ctx context.Context, params *ssm.GetParameterInput, optFns ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}

// Option represents an option to New.
type Option func(o *options)

type options struct {
	client         Client
	ssmOptions     []func(*ssm.Options)
	withDecryption bool
}

// WithClient specifies the client to use. If not specified, one is created
// from the aws.Config passed to New.
func WithClient(client Client) Option {
	return func(o *options) {
		o.client = client
	}
}

// WithSSMOptions wraps ssm.Options for use when creating an ssm.Client.
func WithSSMOptions(opts ...func(*ssm.Options)) Option {
	return func(o *options) {
		o.ssmOptions = append(o.ssmOptions, opts...)
	}
}

// WithDecryption controls whether SecureString parameters are decrypted,
// the default is true. Decryption requires kms:Decrypt on the key used to
// encrypt the parameter.
func WithDecryption(decrypt bool) Option {
	return func(o *options) {
		o.withDecryption = decrypt
	}
}

// T implements file.FS and file.ReadFileFS for the Parameter Store.
type T struct {
	client  Client
	options options
}

var (
	_ file.FS         = (*T)(nil)
	_ file.ReadFileFS = (*T)(nil)
)

// New creates a new instance of T.
func New(cfg aws.Config, opts ...Option) *T {
	pfs := &T{}
	pfs.options.withDecryption = true
	for _, fn := range opts {
		fn(&pfs.options)
	}
	pfs.client = pfs.options.client
	if pfs.client == nil {
		pfs.client = ssm.NewFromConfig(cfg, pfs.options.ssmOptions...)
	}
	return pfs
}

// ParameterName returns the Parameter Store name for name, ie. name with
// any "ssm://" prefix removed.
func ParameterName(name string) string {
	return strings.TrimPrefix(name, schemePrefix)
}

// Scheme implements file.FS.
func (pfs *T) Scheme() string {
	return Scheme
}

// Open implements fs.FS.
func (pfs *T) Open(name string) (fs.File, error) {
	return pfs.OpenCtx(context.Background(), name)
}

// OpenCtx implements file.FS.
func (pfs *T) OpenCtx(ctx context.Context, name string) (fs.File, error) {
	p, err := pfs.get(ctx, "open", name)
	if err != nil {
		return nil, err
	}
	return &parameter{info: p.info(), buf: bytes.NewReader(p.value)}, nil
}

// ReadFile implements file.ReadFileFS.
func (pfs *T) ReadFile(name string) ([]byte, error) {
	return pfs.ReadFileCtx(context.Background(), name)
}

// ReadFileCtx implements file.ReadFileFS.
func (pfs *T) ReadFileCtx(ctx context.Context, name string) ([]byte, error) {
	p, err := pfs.get(ctx, "read", name)
	if err != nil {
		return nil, err
	}
	return p.value, nil
}

// Readlink implements file.FS, the Parameter Store has no symbolic links.
func (pfs *T) Readlink(_ context.Context, name string) (string, error) {
	return "", &fs.PathError{Op: "readlink", Path: name, Err: file.ErrNotImplemented}
}

// Stat implements file.FS. It fetches the parameter, so that its size is
// known, and reports it as a read-only regular file whose modification time
// is that of the parameter's last update.
func (pfs *T) Stat(ctx context.Context, name string) (file.Info, error) {
	p, err := pfs.get(ctx, "stat", name)
	if err != nil {
		return file.Info{}, err
	}
	return p.info(), nil
}

// Lstat implements file.FS, it is the same as Stat.
func (pfs *T) Lstat(ctx context.Context, name string) (file.Info, error) {
	return pfs.Stat(ctx, name)
}

// Join implements file.FS. It joins the components with "/", preserving
// any "ssm://" prefix on the first component.
func (pfs *T) Join(components ...string) string {
	if len(components) == 0 {
		return ""
	}
	prefix := ""
	first := components[0]
	if strings.HasPrefix(first, schemePrefix) {
		prefix = schemePrefix
		components = append([]string{strings.TrimPrefix(first, schemePrefix)}, components[1:]...)
	}
	return prefix + path.Join(components...)
}

// Base implements file.FS.
func (pfs *T) Base(name string) string {
	return path.Base(ParameterName(name))
}

// IsPermissionError implements file.FS.
func (pfs *T) IsPermissionError(err error) bool {
	if errors.Is(err, fs.ErrPermission) {
		return true
	}
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		return apiErr.ErrorCode() == "AccessDeniedException"
	}
	return false
}

// IsNotExist implements file.FS.
func (pfs *T) IsNotExist(err error) bool {
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	_, ok := errors.AsType[*types.ParameterNotFound](err)
	return ok
}

// XAttr implements file.FS, parameters have no extended attributes.
func (pfs *T) XAttr(_ context.Context, _ string, _ file.Info) (file.XAttr, error) {
	return file.XAttr{}, nil
}

// SysXAttr implements file.FS.
func (pfs *T) SysXAttr(existing any, _ file.XAttr) any {
	return existing
}

type paramValue struct {
	name     string
	value    []byte
	modified time.Time
}

func (p paramValue) info() file.Info {
	return file.NewInfo(path.Base(p.name), int64(len(p.value)), 0o444, p.modified, nil)
}

func (pfs *T) get(ctx context.Context, op, name string) (paramValue, error) {
	pname := ParameterName(name)
	if pname == "" {
		return paramValue{}, &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	out, err := pfs.client.GetParameter(ctx, &ssm.GetParameterInput{
		Name:           aws.String(pname),
		WithDecryption: aws.Bool(pfs.options.withDecryption),
	})
	if err != nil {
		return paramValue{}, &fs.PathError{Op: op, Path: name, Err: translateError(err)}
	}
	if out.Parameter == nil {
		return paramValue{}, &fs.PathError{Op: op, Path: name, Err: fmt.Errorf("no parameter returned: %w", fs.ErrNotExist)}
	}
	return paramValue{
		name:     aws.ToString(out.Parameter.Name),
		value:    []byte(aws.ToString(out.Parameter.Value)),
		modified: aws.ToTime(out.Parameter.LastModifiedDate),
	}, nil
}

// translateError wraps Parameter Store errors so that they can be tested
// for using errors.Is with fs.ErrNotExist and fs.ErrPermission, while
// retaining the original error.
func translateError(err error) error {
	if _, ok := errors.AsType[*types.ParameterNotFound](err); ok {
		return fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	if _, ok := errors.AsType[*types.ParameterVersionNotFound](err); ok {
		return fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok && apiErr.ErrorCode() == "AccessDeniedException" {
		return fmt.Errorf("%w: %w", fs.ErrPermission, err)
	}
	return err
}

type parameter struct {
	info file.Info
	buf  *bytes.Reader
}

func (p *parameter) Stat() (fs.FileInfo, error) {
	return p.info, nil
}

func (p *parameter) Read(buf []byte) (int, error) {
	return p.buf.Read(buf)
}

func (p *parameter) Close() error {
	return nil
}
