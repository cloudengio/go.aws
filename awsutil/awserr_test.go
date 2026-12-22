// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package awsutil_test

import (
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"cloudeng.io/aws/awsutil"
	"github.com/aws/smithy-go"
)

func TestIsAccessDenied(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&smithy.GenericAPIError{Code: "AccessDenied"}, true},
		{&smithy.GenericAPIError{Code: "AccessDeniedException"}, true},
		{fmt.Errorf("wrapped: %w", &smithy.GenericAPIError{Code: "AccessDeniedException"}), true},
		{&smithy.GenericAPIError{Code: "ThrottlingException"}, false},
		{fs.ErrPermission, false},
		{nil, false},
	} {
		if got := awsutil.IsAccessDenied(tc.err); got != tc.want {
			t.Errorf("IsAccessDenied(%v): got %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestWrapFSError(t *testing.T) {
	orig := &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "denied"}
	err := awsutil.WrapFSError(fs.ErrPermission, orig)
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("%v: does not wrap fs.ErrPermission", err)
	}
	if apiErr, ok := errors.AsType[*smithy.GenericAPIError](err); !ok || apiErr != orig {
		t.Errorf("%v: original error not retained", err)
	}
}
