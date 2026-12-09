/*
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

package main

import (
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/ccluster/internal/controller/ip"
)

// TestValidateFlags writes the flag and variable names out: main registers the flags under
// the same constants validateFlags reports, so renaming a flag fails this test.
func TestValidateFlags(t *testing.T) {
	const (
		whileFailingFlag = "--recheck-while-failing"
		whileFailingEnv  = "$CCLUSTER_RECHECK_WHILE_FAILING"
		whenVerifiedFlag = "--recheck-when-verified"
		whenVerifiedEnv  = "$CCLUSTER_RECHECK_WHEN_VERIFIED"
	)
	whileFailing, whenVerified := recheckWhileFailing, recheckWhenVerified
	t.Cleanup(func() {
		recheckWhileFailing, recheckWhenVerified = whileFailing, whenVerified
	})
	for _, tc := range []struct {
		name         string
		whileFailing time.Duration
		whenVerified time.Duration
		wantFlag     string
		wantEnv      string
	}{
		{
			name:         "defaults are valid",
			whileFailing: ip.DefaultRecheckWhileFailing,
			whenVerified: ip.DefaultRecheckWhenVerified,
		},
		{
			name:         "zero while failing is rejected",
			whileFailing: 0,
			whenVerified: time.Minute,
			wantFlag:     whileFailingFlag,
			wantEnv:      whileFailingEnv,
		},
		{
			name:         "negative while failing is rejected",
			whileFailing: -time.Second,
			whenVerified: time.Minute,
			wantFlag:     whileFailingFlag,
			wantEnv:      whileFailingEnv,
		},
		{
			name:         "zero when verified is rejected",
			whileFailing: 30 * time.Second,
			whenVerified: 0,
			wantFlag:     whenVerifiedFlag,
			wantEnv:      whenVerifiedEnv,
		},
		{
			name:         "negative when verified is rejected",
			whileFailing: 30 * time.Second,
			whenVerified: -time.Minute,
			wantFlag:     whenVerifiedFlag,
			wantEnv:      whenVerifiedEnv,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recheckWhileFailing = tc.whileFailing
			recheckWhenVerified = tc.whenVerified
			err := validateFlags()
			if tc.wantFlag == "" {
				if err != nil {
					t.Fatalf("validateFlags() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantFlag) ||
				!strings.Contains(err.Error(), tc.wantEnv) {
				t.Fatalf("validateFlags() error = %v, want one naming %s and %s", err, tc.wantFlag, tc.wantEnv)
			}
		})
	}
}
