/*
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

// Package manager holds the controller-manager bootstrap shared by the
// ccluster-cp-operator and ccluster-ip-operator binaries. Everything here is
// operator-agnostic: flag parsing, logging, the metrics and webhook servers,
// health probes, and the manager lifecycle. Each binary supplies only its own
// scheme, leader-election identity, and controller wiring.
package manager

import (
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"strings"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"github.com/KimMachineGun/automemlimit/memlimit"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

// Options describes the parts of a manager that differ between operators.
type Options struct {
	// Name identifies the operator in log output, e.g. "ccluster-cp-operator".
	Name string

	// LeaderElectionID is the name of the Lease used for leader election. It
	// MUST be distinct per operator: two managers sharing an ID would contend
	// for a single lease if they ever ran in the same namespace.
	LeaderElectionID string

	// Scheme carries the API types this operator reconciles.
	Scheme *runtime.Scheme

	// ValidateFlags checks the operator's own flags once they are parsed, before the
	// manager connects to a cluster, so a bad flag fails fast with its own error. May be
	// nil.
	ValidateFlags func() error

	// UncachedObjects are the kinds the manager's client reads from the API server rather
	// than its cache, so the manager never lists or watches all of them. For a kind read
	// rarely and selectively, by a field selector the cache cannot serve without an
	// index, and too numerous or too busy to cache cluster-wide. May be nil.
	UncachedObjects []client.Object

	// SetupControllers registers the operator's controllers with the manager.
	// May be nil for an operator that has no controllers yet.
	SetupControllers func(mgr ctrl.Manager) error
}

// Run parses the standard controller-manager flags, builds a manager from
// opts, registers its controllers, and blocks until the process is signalled.
func Run(opts Options) error {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&webhookCertPath, "webhook-cert-path", "", "The directory that contains the webhook certificate.")
	flag.StringVar(&webhookCertName, "webhook-cert-name", "tls.crt", "The name of the webhook certificate file.")
	flag.StringVar(&webhookCertKey, "webhook-cert-key", "tls.key", "The name of the webhook key file.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	zapOpts := zap.Options{
		Development: true,
	}
	zapOpts.BindFlags(flag.CommandLine)
	flag.Parse()

	if opts.ValidateFlags != nil {
		if err := opts.ValidateFlags(); err != nil {
			return err
		}
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zapOpts)))
	setupLog := ctrl.Log.WithName("setup").WithValues("operator", opts.Name)

	// Sets the Go runtime's memory limit to 90% of the container's, unless GOMEMLIMIT is
	// set. The headroom covers memory the container is charged for but the runtime does
	// not track, so the garbage collector works harder before the container is OOMKilled.
	if limit, err := memlimit.Set(); err != nil {
		setupLog.Info("Left the Go memory limit unset", "reason", err.Error())
	} else {
		setupLog.Info("Set the Go memory limit", "bytes", limit)
	}

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("Disabling HTTP/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	// Initial webhook TLS options
	webhookTLSOpts := tlsOpts
	webhookServerOptions := webhook.Options{
		TLSOpts: webhookTLSOpts,
	}

	if len(webhookCertPath) > 0 {
		setupLog.Info("Initializing webhook certificate watcher using provided certificates",
			"webhook-cert-path", webhookCertPath, "webhook-cert-name", webhookCertName, "webhook-cert-key", webhookCertKey)

		webhookServerOptions.CertDir = webhookCertPath
		webhookServerOptions.CertName = webhookCertName
		webhookServerOptions.KeyName = webhookCertKey
	}

	webhookServer := webhook.NewServer(webhookServerOptions)

	// Metrics endpoint is enabled in the operator's kustomize overlay. The Metrics options
	// configure the server. More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.1/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC is configured in the operator's
		// rbac kustomization. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.1/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// If the certificate is not specified, controller-runtime will automatically
	// generate self-signed certificates for the metrics server. While convenient for development and testing,
	// this setup is not recommended for production.
	//
	// TODO(user): If you enable certManager, uncomment the following lines:
	// - [METRICS-WITH-CERTS] at config/<operator>/kustomization.yaml to generate and use certificates
	// managed by cert-manager for the metrics server.
	// - [PROMETHEUS-WITH-CERTS] at config/prometheus/kustomization.yaml for TLS certification.
	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		// Neither operator reads managedFields, so the cache does not keep them.
		Cache:                  cache.Options{DefaultTransform: cache.TransformStripManagedFields()},
		Scheme:                 opts.Scheme,
		Client:                 client.Options{Cache: &client.CacheOptions{DisableFor: opts.UncachedObjects}},
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       opts.LeaderElectionID,
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		return fmt.Errorf("unable to start manager: %w", err)
	}

	if opts.SetupControllers != nil {
		if err := opts.SetupControllers(mgr); err != nil {
			return fmt.Errorf("unable to set up controllers: %w", err)
		}
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return fmt.Errorf("unable to set up health check: %w", err)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return fmt.Errorf("unable to set up ready check: %w", err)
	}

	setupLog.Info("Starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		return fmt.Errorf("problem running manager: %w", err)
	}
	return nil
}

// EnvPrefix starts the environment variable each operator's own flags default to:
// --catalog-revision reads CCLUSTER_CATALOG_REVISION. The operator charts set them from
// manager.envOverrides, a map, so an install changes one setting with one --set, where
// manager.args, a list, can only be replaced whole. The operator-agnostic flags of this
// package, --leader-elect among them, stay flags only.
const EnvPrefix = "CCLUSTER_"

// FlagEnvVar returns the environment variable an operator flag named name defaults to.
func FlagEnvVar(name string) string {
	return EnvPrefix + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// DefaultFlagsFromEnv sets every flag of fs not in inherited from its environment
// variable, when that is set and not empty, and names the variable in the flag's help.
// It runs before flag.Parse, so a flag given on the command line still takes precedence.
func DefaultFlagsFromEnv(fs *flag.FlagSet, inherited map[string]bool, getenv func(string) string) error {
	var errs []error
	fs.VisitAll(func(f *flag.Flag) {
		if inherited[f.Name] {
			return
		}
		env := FlagEnvVar(f.Name)
		f.Usage += " Environment: $" + env + "."
		if value := getenv(env); value != "" {
			if err := fs.Set(f.Name, value); err != nil {
				errs = append(errs, fmt.Errorf("invalid value %q for $%s: %w", value, env, err))
			}
		}
	})
	return errors.Join(errs...)
}
