/*
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

// ccluster-ip-operator runs in an infra-plane cluster.
//
// It runs every catalogs/cluster_base component's Verifier against the CCLClusterConfig
// singleton and reports the outcome there, along with the cluster's labelled
// LoadBalancers. It installs nothing.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	apiregistrationv1 "k8s.io/kube-aggregator/pkg/apis/apiregistration/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	cclusternvidiacomv1alpha1 "github.com/NVIDIA/ccluster/api/ccluster/v1alpha1"
	certmanagerv1 "github.com/NVIDIA/ccluster/internal/api/certmanager/v1"
	kaiv1 "github.com/NVIDIA/ccluster/internal/api/kai/v1"
	"github.com/NVIDIA/ccluster/internal/controller/ip"
	"github.com/NVIDIA/ccluster/internal/manager"
	verifierregistry "github.com/NVIDIA/ccluster/internal/registry/verifier_registry"
)

var scheme = runtime.NewScheme()

// Re-verification intervals registered on flag.CommandLine in main and read in
// setupControllers. manager.Run owns flag.Parse, and calls ValidateFlags and
// SetupControllers only after it.
var (
	recheckWhileFailing time.Duration
	recheckWhenVerified time.Duration
)

// Names of the re-verification flags, shared by main, which registers them, and
// validateFlags, which names them and their CCLUSTER_ variables in its errors.
const (
	recheckWhileFailingFlag = "recheck-while-failing"
	recheckWhenVerifiedFlag = "recheck-when-verified"
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(cclusternvidiacomv1alpha1.AddToScheme(scheme))
	// APIServices, which metrics_server's Verifier reads.
	utilruntime.Must(apiregistrationv1.AddToScheme(scheme))
	// ClusterIssuers, which final_stack's Verifier reads.
	utilruntime.Must(certmanagerv1.AddToScheme(scheme))
	// KAI Configs and SchedulingShards, which kai_scheduler's Verifier reads.
	utilruntime.Must(kaiv1.AddToScheme(scheme))
}

func main() {
	inherited := map[string]bool{}
	flag.VisitAll(func(f *flag.Flag) { inherited[f.Name] = true })

	flag.DurationVar(&recheckWhileFailing, recheckWhileFailingFlag, ip.DefaultRecheckWhileFailing,
		"How often every cluster_base Verifier runs again while any component fails or "+
			"two LoadBalancers conflict. Must be positive.")
	flag.DurationVar(&recheckWhenVerified, recheckWhenVerifiedFlag, ip.DefaultRecheckWhenVerified,
		"How often every cluster_base Verifier runs again once all components pass and "+
			"no LoadBalancers conflict. Must be positive.")

	if err := manager.DefaultFlagsFromEnv(flag.CommandLine, inherited, os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	err := manager.Run(manager.Options{
		Name:             "ccluster-ip-operator",
		LeaderElectionID: "ip.ccluster.nvidia.com",
		Scheme:           scheme,
		ValidateFlags:    validateFlags,
		// Leases, which the argo_rollouts and cert_manager Verifiers list by name. Caching
		// them would watch every node's heartbeat Lease and every controller's leader Lease.
		UncachedObjects:  []client.Object{&coordinationv1.Lease{}},
		SetupControllers: setupControllers,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// validateFlags rejects a non-positive re-verification interval. Each error names the flag
// and its variable: chart installs set the variable, through manager.envOverrides.
func validateFlags() error {
	for _, interval := range []struct {
		flag  string
		value time.Duration
	}{
		{flag: recheckWhileFailingFlag, value: recheckWhileFailing},
		{flag: recheckWhenVerifiedFlag, value: recheckWhenVerified},
	} {
		if interval.value <= 0 {
			return fmt.Errorf("--%s or $%s must be positive, got %s",
				interval.flag, manager.FlagEnvVar(interval.flag), interval.value)
		}
	}
	return nil
}

// setupControllers registers every controller owned by the infra-plane operator.
func setupControllers(mgr ctrl.Manager) error {
	if err := (&ip.CCLClusterConfigReconciler{
		Client:              mgr.GetClient(),
		Scheme:              mgr.GetScheme(),
		Verifiers:           verifierregistry.Get(),
		RecheckWhileFailing: recheckWhileFailing,
		RecheckWhenVerified: recheckWhenVerified,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create controller CCLClusterConfig: %w", err)
	}
	return nil
}
