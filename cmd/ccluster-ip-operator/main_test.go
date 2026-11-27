/*
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

package main

import (
	"flag"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/ccluster/internal/controller/ip"
	"github.com/NVIDIA/ccluster/internal/manager"
)

func TestValidateFlags(t *testing.T) {
	for _, tc := range []struct {
		name         string
		whileFailing time.Duration
		whenVerified time.Duration
		wantFlag     string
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
			wantFlag:     "--recheck-while-failing",
		},
		{
			name:         "negative while failing is rejected",
			whileFailing: -time.Second,
			whenVerified: time.Minute,
			wantFlag:     "--recheck-while-failing",
		},
		{
			name:         "zero when verified is rejected",
			whileFailing: 30 * time.Second,
			whenVerified: 0,
			wantFlag:     "--recheck-when-verified",
		},
		{
			name:         "negative when verified is rejected",
			whileFailing: 30 * time.Second,
			whenVerified: -time.Minute,
			wantFlag:     "--recheck-when-verified",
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
			if err == nil || !strings.Contains(err.Error(), tc.wantFlag) {
				t.Fatalf("validateFlags() error = %v, want one naming %s", err, tc.wantFlag)
			}
		})
	}
}

func TestRecheckFlagsFromEnv(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	whileFailing := fs.Duration("recheck-while-failing", ip.DefaultRecheckWhileFailing, "")
	whenVerified := fs.Duration("recheck-when-verified", ip.DefaultRecheckWhenVerified, "")

	err := manager.DefaultFlagsFromEnv(fs, nil, func(name string) string {
		return map[string]string{
			"CCLUSTER_RECHECK_WHILE_FAILING": "15s",
			"CCLUSTER_RECHECK_WHEN_VERIFIED": "2m",
		}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	if *whileFailing != 15*time.Second || *whenVerified != 2*time.Minute {
		t.Errorf("got %s and %s, want 15s and 2m", *whileFailing, *whenVerified)
	}
}
