// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// TestSilentFlagParsing checks that urfave/cli parses --silent the way
// parseSilence assumes: a bare flag takes no value, tags need "=", unknown
// tags are rejected, and the flag is not accepted after the subcommand.
func TestSilentFlagParsing(t *testing.T) {
	t.Setenv("ZVM_PATH", t.TempDir())
	zvmApp.Writer = new(bytes.Buffer)
	zvmApp.ErrWriter = new(bytes.Buffer)

	tests := []struct {
		args    []string
		wantErr bool
	}{
		{args: []string{"zvm", "--silent", "version"}},
		{args: []string{"zvm", "--silent=auc", "version"}},
		{args: []string{"zvm", "--silent=bogus", "version"}, wantErr: true},
		{args: []string{"zvm", "version", "--silent"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args[1:], " "), func(t *testing.T) {
			err := zvmApp.Run(context.Background(), tt.args)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Run(%q) error = %v, wantErr %v", tt.args, err, tt.wantErr)
			}
		})
	}
}
