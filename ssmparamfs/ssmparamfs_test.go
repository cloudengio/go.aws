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
	"sync"
	"testing"
	"time"

	"cloudeng.io/aws/ssmparamfs"
	"cloudeng.io/cmdutil/cmdconfig"
	"cloudeng.io/file"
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
	gate       chan struct{} // if non-nil, GetParameter blocks until it is closed.

	mu      sync.Mutex
	decrypt []bool
	names   []string
}

var modTime = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// returnedName mimics the Parameter Store, which returns the name of the
// parameter without any version or label selector, and an ARN as is.
func returnedName(name string) string {
	if strings.HasPrefix(name, "arn:") {
		return name
	}
	if i := strings.LastIndex(name, ":"); i > 0 {
		return name[:i]
	}
	return name
}

func (f *fakeClient) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.names)
}

func (f *fakeClient) GetParameter(_ context.Context, in *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	name := aws.ToString(in.Name)
	f.mu.Lock()
	f.decrypt = append(f.decrypt, aws.ToBool(in.WithDecryption))
	f.names = append(f.names, name)
	f.mu.Unlock()
	if f.gate != nil {
		<-f.gate
	}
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
		Name:             aws.String(returnedName(name)),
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

func TestParameterName(t *testing.T) {
	for _, tc := range []struct {
		name, want string
	}{
		{"/app/config.yml", "/app/config.yml"},
		{"ssm:///app/config.yml", "/app/config.yml"},
		{"ssm://app/config.yml", "/app/config.yml"},
		{"app/config.yml", "/app/config.yml"},
		{"ssm://config", "config"},
		{"config", "config"},
		{"/app/config.yml:3", "/app/config.yml:3"},
		{"arn:aws:ssm:us-east-1:123456789012:parameter/app/config.yml", "arn:aws:ssm:us-east-1:123456789012:parameter/app/config.yml"},
		{"ssm://", ""},
	} {
		if got := ssmparamfs.ParameterName(tc.name); got != tc.want {
			t.Errorf("ParameterName(%q): got %q, want %q", tc.name, got, tc.want)
		}
	}

	// A two-slash URI, as produced by Join with a two-slash directory,
	// is read as a hierarchical name.
	ctx := context.Background()
	pfs, client := newFS(map[string]string{"/app/config.yml": "a: 1\n"})
	name := pfs.Join("ssm://app", "config.yml")
	if _, err := pfs.Stat(ctx, name); err != nil {
		t.Fatalf("Stat(%q): %v", name, err)
	}
	if got, want := client.names, []string{"/app/config.yml"}; len(got) != 1 || got[0] != want[0] {
		t.Errorf("Stat(%q): requested %v, want %v", name, got, want)
	}
}

func TestSelectorsAndARNs(t *testing.T) {
	ctx := context.Background()
	arn := "arn:aws:ssm:us-east-1:123456789012:parameter/app/config.yml"
	pfs, _ := newFS(map[string]string{
		"/app/config.yml:3":    "version: 3\n",
		"/app/config.yml:prod": "label: prod\n",
		arn:                    "shared: true\n",
	})
	for _, tc := range []struct {
		name, value string
	}{
		{"ssm:///app/config.yml:3", "version: 3\n"},
		{"/app/config.yml:prod", "label: prod\n"},
		{arn, "shared: true\n"},
		{"ssm://" + arn, "shared: true\n"},
	} {
		fi, err := pfs.Stat(ctx, tc.name)
		if err != nil {
			t.Fatalf("Stat(%q): %v", tc.name, err)
		}
		if got, want := fi.Name(), "config.yml"; got != want {
			t.Errorf("Stat(%q).Name: got %q, want %q", tc.name, got, want)
		}
		data, err := pfs.ReadFileCtx(ctx, tc.name)
		if err != nil || string(data) != tc.value {
			t.Errorf("ReadFileCtx(%q): got %q, %v, want %q", tc.name, data, err, tc.value)
		}
	}
}

func TestCache(t *testing.T) {
	ctx := context.Background()
	params := map[string]string{"/app/config.yml": "name: test\n"}

	// Without a cache, Stat followed by ReadFile makes two calls.
	pfs, client := newFS(params)
	if _, err := pfs.Stat(ctx, "/app/config.yml"); err != nil {
		t.Fatal(err)
	}
	if _, err := pfs.ReadFileCtx(ctx, "/app/config.yml"); err != nil {
		t.Fatal(err)
	}
	if got, want := client.calls(), 2; got != want {
		t.Errorf("uncached: got %v calls, want %v", got, want)
	}

	// With a cache, the value fetched by Stat is reused by ReadFile and Open,
	// including via the URI form of the name.
	pfs, client = newFS(params, ssmparamfs.WithCache(time.Hour))
	if _, err := pfs.Stat(ctx, "/app/config.yml"); err != nil {
		t.Fatal(err)
	}
	data, err := pfs.ReadFileCtx(ctx, "ssm:///app/config.yml")
	if err != nil {
		t.Fatal(err)
	}
	data[0] = 'X' // must not modify the cached value.
	f, err := pfs.OpenCtx(ctx, "/app/config.yml")
	if err != nil {
		t.Fatal(err)
	}
	data, err = io.ReadAll(f)
	if err != nil || string(data) != "name: test\n" {
		t.Errorf("cached: read %q, %v", data, err)
	}
	if got, want := client.calls(), 1; got != want {
		t.Errorf("cached: got %v calls, want %v", got, want)
	}
}

func TestCacheMissesAndExpiry(t *testing.T) {
	ctx := context.Background()
	params := map[string]string{"/app/config.yml": "name: test\n"}

	// Parameters that are not found are not cached.
	pfs, client := newFS(params, ssmparamfs.WithCache(time.Hour))
	for range 2 {
		if _, err := pfs.Stat(ctx, "/app/missing.yml"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("missing: got %v, want fs.ErrNotExist", err)
		}
	}
	if got, want := client.calls(), 2; got != want {
		t.Errorf("missing: got %v calls, want %v", got, want)
	}

	// Cached values expire.
	pfs, client = newFS(params, ssmparamfs.WithCache(time.Millisecond))
	if _, err := pfs.Stat(ctx, "/app/config.yml"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := pfs.ReadFileCtx(ctx, "/app/config.yml"); err != nil {
		t.Fatal(err)
	}
	if got, want := client.calls(), 2; got != want {
		t.Errorf("expired: got %v calls, want %v", got, want)
	}
}

func TestConcurrentRequestsCombined(t *testing.T) {
	ctx := context.Background()
	pfs, client := newFS(map[string]string{"/app/config.yml": "name: test\n"})
	client.gate = make(chan struct{})

	const n = 10
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			data, err := pfs.ReadFileCtx(ctx, "/app/config.yml")
			if err == nil && string(data) != "name: test\n" {
				err = errors.New("unexpected value: " + string(data))
			}
			errs <- err
		})
	}
	// Give every goroutine time to join the call in flight.
	time.Sleep(100 * time.Millisecond)
	close(client.gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if got, want := client.calls(), 1; got != want {
		t.Errorf("got %v calls, want %v", got, want)
	}
}

func TestOtherMethods(t *testing.T) {
	ctx := context.Background()
	pfs, _ := newFS(map[string]string{"/app/config.yml": "name: test\n"})

	if _, err := pfs.Readlink(ctx, "/app/config.yml"); !errors.Is(err, file.ErrNotImplemented) {
		t.Errorf("Readlink: got %v, want file.ErrNotImplemented", err)
	}
	fi, err := pfs.Lstat(ctx, "/app/config.yml")
	if err != nil || fi.Name() != "config.yml" || fi.Size() != int64(len("name: test\n")) {
		t.Errorf("Lstat: got %v, %v", fi, err)
	}
	f, err := pfs.Open("ssm:///app/config.yml")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer f.Close()
	ffi, err := f.Stat()
	if err != nil || ffi.Name() != "config.yml" || ffi.Mode().Perm() != 0o444 {
		t.Errorf("Open.Stat: got %v, %v", ffi, err)
	}

	// IsPermissionError and IsNotExist also recognise errors that were not
	// returned by this FS.
	if !pfs.IsPermissionError(&smithy.GenericAPIError{Code: "AccessDeniedException"}) {
		t.Errorf("IsPermissionError: raw AccessDeniedException not recognised")
	}
	if pfs.IsPermissionError(&smithy.GenericAPIError{Code: "ThrottlingException"}) {
		t.Errorf("IsPermissionError: ThrottlingException recognised")
	}
	if !pfs.IsNotExist(&types.ParameterNotFound{}) {
		t.Errorf("IsNotExist: raw ParameterNotFound not recognised")
	}
}

func TestNewDefaultClient(t *testing.T) {
	called := false
	pfs := ssmparamfs.New(aws.Config{Region: "us-east-1"},
		ssmparamfs.WithSSMOptions(func(*ssm.Options) { called = true }))
	if pfs == nil || !called {
		t.Errorf("New without WithClient: got %v, ssm options applied: %v", pfs, called)
	}
}
