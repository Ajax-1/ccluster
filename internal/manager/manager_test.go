/*
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

package manager

import (
	"flag"
	"strings"
	"testing"
	"time"
)

func TestDefaultFlagsFromEnv(t *testing.T) {
	const (
		revisionEnv   = "CCLUSTER_CATALOG_REVISION"
		revisionValue = "v1.2.3"
	)
	newFlags := func() (*flag.FlagSet, *string, *int, *time.Duration, *string) {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		inheritedFlag := fs.String("kubeconfig", "", "")
		revision := fs.String("catalog-revision", "main", "")
		workers := fs.Int("componentset-max-concurrent-reconciles", 4, "")
		resync := fs.Duration("infraplane-resync-period", 5*time.Minute, "")
		return fs, revision, workers, resync, inheritedFlag
	}
	inherited := map[string]bool{"kubeconfig": true}
	env := func(vars map[string]string) func(string) string {
		return func(name string) string { return vars[name] }
	}

	t.Run("environment sets each type", func(t *testing.T) {
		fs, revision, workers, resync, _ := newFlags()
		dnsEnabled := fs.Bool("dns-enabled", false, "")
		err := DefaultFlagsFromEnv(fs, inherited, env(map[string]string{
			revisionEnv: revisionValue,
			"CCLUSTER_COMPONENTSET_MAX_CONCURRENT_RECONCILES": "8",
			"CCLUSTER_INFRAPLANE_RESYNC_PERIOD":               "1m",
			"CCLUSTER_DNS_ENABLED":                            "true",
		}))
		if err != nil {
			t.Fatal(err)
		}
		if *revision != revisionValue || *workers != 8 || *resync != time.Minute || !*dnsEnabled {
			t.Errorf("got %q, %d, %s, %t", *revision, *workers, *resync, *dnsEnabled)
		}
	})

	t.Run("command line wins", func(t *testing.T) {
		fs, revision, _, _, _ := newFlags()
		if err := DefaultFlagsFromEnv(fs, inherited,
			env(map[string]string{revisionEnv: revisionValue})); err != nil {
			t.Fatal(err)
		}
		if err := fs.Parse([]string{"--catalog-revision=feature"}); err != nil {
			t.Fatal(err)
		}
		if *revision != "feature" {
			t.Errorf("revision = %q, want the command line's", *revision)
		}
	})

	t.Run("unset and empty keep the default", func(t *testing.T) {
		fs, revision, _, _, _ := newFlags()
		if err := DefaultFlagsFromEnv(fs, inherited,
			env(map[string]string{revisionEnv: ""})); err != nil {
			t.Fatal(err)
		}
		if *revision != "main" {
			t.Errorf("revision = %q, want the default", *revision)
		}
	})

	t.Run("inherited flags have no variable", func(t *testing.T) {
		fs, _, _, _, kubeconfig := newFlags()
		if err := DefaultFlagsFromEnv(fs, inherited,
			env(map[string]string{"CCLUSTER_KUBECONFIG": "/tmp/config"})); err != nil {
			t.Fatal(err)
		}
		if *kubeconfig != "" {
			t.Errorf("kubeconfig = %q, want it untouched", *kubeconfig)
		}
	})

	t.Run("invalid value names the variable and the value", func(t *testing.T) {
		fs, _, _, _, _ := newFlags()
		err := DefaultFlagsFromEnv(fs, inherited,
			env(map[string]string{"CCLUSTER_COMPONENTSET_MAX_CONCURRENT_RECONCILES": "many"}))
		if err == nil || !strings.Contains(err.Error(), "CCLUSTER_COMPONENTSET_MAX_CONCURRENT_RECONCILES") ||
			!strings.Contains(err.Error(), `"many"`) {
			t.Errorf("error = %v, want one naming the variable and the value", err)
		}
	})
}
