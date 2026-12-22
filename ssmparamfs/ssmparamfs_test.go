// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package ssmparamfs_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"
	"time"

	"cloudeng.io/aws/ssmparamfs"
	"cloudeng.io/cmdutil/cmdconfig"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"
)

type fakeClient struct {
	params     map[string]string
	denied     map[string]bool
	versionErr map[string]bool
	nilParam   map[string]bool
	decrypt    []bool
}

var modTime = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func (f *fakeClient) GetParameter(_ context.Context, in *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	name := aws.ToString(in.Name)
	f.decrypt = append(f.decrypt, aws.ToBool(in.WithDecryption))
	if f.denied[name] {
		return nil, &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "denied"}
	}
	if f.versionErr[name] {
		return nil, &types.ParameterVersionNotFound{}
	}
	if f.nilParam[name] {
		return &ssm.GetParameterOutput{}, nil
	}
	v, ok := f.params[name]
	if !ok {
		return nil, &types.ParameterNotFound{}
	}
	return &ssm.GetParameterOutput{Parameter: &types.Parameter{
		Name:             aws.String(name),
		Value:            aws.String(v),
		LastModifiedDate: aws.Time(modTime),
	}}, nil
}

func newFS(params map[string]string, opts ...ssmparamfs.Option) (*ssmparamfs.T, *fakeClient) {
	client := &fakeClient{
		params:     params,
		denied:     map[string]bool{"/app/denied.yml": true},
		versionErr: map[string]bool{"/app/missing-ver.yml": true},
		nilParam:   map[string]bool{"/app/nil.yml": true},
	}
	return ssmparamfs.New(aws.Config{}, append([]ssmparamfs.Option{ssmparamfs.WithClient(client)}, opts...)...), client
}

func TestReadAndStat(t *testing.T) {
	ctx := context.Background()
	pfs, client := newFS(map[string]string{"/app/config.yml": "name: test\n"})

	for _, name := range []string{"/app/config.yml", "ssm:///app/config.yml"} {
		data, err := pfs.ReadFileCtx(ctx, name)
		if err != nil {
			t.Fatalf("ReadFileCtx(%q): %v", name, err)
		}
		if got, want := string(data), "name: test\n"; got != want {
			t.Errorf("ReadFileCtx(%q): got %q, want %q", name, got, want)
		}

		fi, err := pfs.Stat(ctx, name)
		if err != nil {
			t.Fatalf("Stat(%q): %v", name, err)
		}
		if got, want := fi.Name(), "config.yml"; got != want {
			t.Errorf("Stat(%q).Name: got %q, want %q", name, got, want)
		}
		if got, want := fi.Size(), int64(len("name: test\n")); got != want {
			t.Errorf("Stat(%q).Size: got %v, want %v", name, got, want)
		}
		if fi.IsDir() || !fi.ModTime().Equal(modTime) {
			t.Errorf("Stat(%q): unexpected IsDir %v or ModTime %v", name, fi.IsDir(), fi.ModTime())
		}

		f, err := pfs.OpenCtx(ctx, name)
		if err != nil {
			t.Fatalf("OpenCtx(%q): %v", name, err)
		}
		data, err = io.ReadAll(f)
		if err != nil || string(data) != "name: test\n" {
			t.Errorf("OpenCtx(%q): read %q, %v", name, data, err)
		}
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}
	for i, d := range client.decrypt {
		if !d {
			t.Errorf("call %v: WithDecryption not set by default", i)
		}
	}
}

func TestErrors(t *testing.T) {
	ctx := context.Background()
	pfs, _ := newFS(map[string]string{})

	_, err := pfs.Stat(ctx, "ssm:///app/missing.yml")
	if !errors.Is(err, fs.ErrNotExist) || !pfs.IsNotExist(err) {
		t.Errorf("missing parameter: got %v, want fs.ErrNotExist", err)
	}
	if _, ok := errors.AsType[*types.ParameterNotFound](err); !ok {
		t.Errorf("missing parameter: original error not retained: %v", err)
	}
	_, err = pfs.ReadFileCtx(ctx, "/app/denied.yml")
	if !errors.Is(err, fs.ErrPermission) || !pfs.IsPermissionError(err) {
		t.Errorf("denied parameter: got %v, want fs.ErrPermission", err)
	}
	if pfs.IsNotExist(err) {
		t.Errorf("denied parameter reported as not existing: %v", err)
	}
	if _, err := pfs.ReadFileCtx(ctx, "ssm://"); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("empty name: got %v, want fs.ErrInvalid", err)
	}
	_, err = pfs.ReadFileCtx(ctx, "/app/missing-ver.yml")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing version: got %v, want fs.ErrNotExist", err)
	}
	if _, ok := errors.AsType[*types.ParameterVersionNotFound](err); !ok {
		t.Errorf("missing version: original error not retained: %v", err)
	}
	if _, err := pfs.ReadFileCtx(ctx, "/app/nil.yml"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("nil parameter: got %v, want fs.ErrNotExist", err)
	}
}

func TestPaths(t *testing.T) {
	pfs, _ := newFS(nil, ssmparamfs.WithDecryption(false))
	for _, tc := range []struct {
		components []string
		want       string
	}{
		{[]string{"ssm:///app", "config.yml"}, "ssm:///app/config.yml"},
		{[]string{"ssm:///app/", "/sub/", "config.yml"}, "ssm:///app/sub/config.yml"},
		{[]string{"/app", "config.yml"}, "/app/config.yml"},
		{nil, ""},
	} {
		if got := pfs.Join(tc.components...); got != tc.want {
			t.Errorf("Join(%q): got %q, want %q", tc.components, got, tc.want)
		}
	}
	if got, want := pfs.Base("ssm:///app/config.yml"), "config.yml"; got != want {
		t.Errorf("Base: got %q, want %q", got, want)
	}
	if got, want := pfs.Scheme(), "ssm"; got != want {
		t.Errorf("Scheme: got %q, want %q", got, want)
	}
}

func TestDecryptionOption(t *testing.T) {
	pfs, client := newFS(map[string]string{"/a.yml": "x: 1\n"}, ssmparamfs.WithDecryption(false))
	if _, err := pfs.ReadFile("/a.yml"); err != nil {
		t.Fatal(err)
	}
	if len(client.decrypt) != 1 || client.decrypt[0] {
		t.Errorf("WithDecryption(false) not honored: %v", client.decrypt)
	}
}

// TestCmdconfig checks that configuration files, including YAML anchors
// defined in one file and used in another, can be located and loaded via
// cmdconfig from the Parameter Store.
func TestCmdconfig(t *testing.T) {
	ctx := context.Background()
	pfs, _ := newFS(map[string]string{
		"/app/anchors.yml": "hosts: &hosts\n  - a.example.com\n",
		"/app/config.yml":  "name: test\nallowed: *hosts\n",
	})
	var ff cmdconfig.FilesFlag
	if err := ff.Set("anchors.yml,config.yml"); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Name    string   `yaml:"name"`
		Hosts   []string `yaml:"hosts"`
		Allowed []string `yaml:"allowed"`
	}
	loc, err := cmdconfig.Load(ctx, &cfg, &ff, cmdconfig.Spec{Dirs: []string{"ssm:///app"}, FS: pfs})
	if err != nil {
		t.Fatalf("cmdconfig.Load: %v", err)
	}
	if got, want := strings.Join(loc.YAML, ","), "ssm:///app/anchors.yml,ssm:///app/config.yml"; got != want {
		t.Errorf("located: got %q, want %q", got, want)
	}
	if cfg.Name != "test" || len(cfg.Allowed) != 1 || cfg.Allowed[0] != "a.example.com" {
		t.Errorf("unexpected configuration: %+v", cfg)
	}

	if err := ff.Set("anchors.yml,missing.yml"); err != nil {
		t.Fatal(err)
	}
	if _, err := cmdconfig.Load(ctx, &cfg, &ff, cmdconfig.Spec{Dirs: []string{"ssm:///app"}, FS: pfs}); err == nil || !strings.Contains(err.Error(), "missing.yml") {
		t.Errorf("missing file: got %v, want an error naming missing.yml", err)
	}
}
