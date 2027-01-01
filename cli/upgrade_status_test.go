// Copyright 2027 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

//go:build !noAutoUpgrades

package cli

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type rateLimitedReleaseTransport struct{}

func (rateLimitedReleaseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusForbidden,
		Body:       io.NopCloser(strings.NewReader(`{"message":"API rate limit exceeded"}`)),
	}, nil
}

func TestLatestReleaseRejectsRateLimit(t *testing.T) {
	original := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = original })
	http.DefaultClient = &http.Client{Transport: rateLimitedReleaseTransport{}}

	release, err := getLatestGitHubRelease("tristanisham", "zvm")
	if release != nil || err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected nil release and HTTP 403 error, got release=%v, err=%v", release != nil, err)
	}
}
